/*
Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"time"

	"github.com/go-logr/logr"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	seaweedv1 "github.com/seaweedfs/seaweedfs-operator/api/v1"
	"github.com/seaweedfs/seaweedfs/weed/s3api/s3tables"
)

const (
	// TableBucketFinalizer protects the CR until reclaimPolicy is honored.
	TableBucketFinalizer = "seaweed.seaweedfs.com/tablebucket-protection"
)

// TableBucketReconciler reconciles TableBucket resources into Iceberg table
// buckets on a referenced Seaweed cluster.
type TableBucketReconciler struct {
	client.Client
	Log      logr.Logger
	Scheme   *runtime.Scheme
	Recorder record.EventRecorder

	AdminFactory   TableBucketAdminFactory
	ResyncInterval time.Duration
}

// +kubebuilder:rbac:groups=seaweed.seaweedfs.com,resources=tablebuckets,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=seaweed.seaweedfs.com,resources=tablebuckets/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=seaweed.seaweedfs.com,resources=tablebuckets/finalizers,verbs=update

// Reconcile drives a TableBucket to match its spec.
func (r *TableBucketReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := r.Log.WithValues("tablebucket", req.NamespacedName)

	var tb seaweedv1.TableBucket
	if err := r.Get(ctx, req.NamespacedName, &tb); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	name := tb.ResolvedName()
	seaweedNS := tb.Spec.SeaweedRef.Namespace
	if seaweedNS == "" {
		seaweedNS = tb.Namespace
	}

	if tb.DeletionTimestamp.IsZero() {
		permitted, err := seaweedRefPermitted(ctx, r.Client, tb.Spec.SeaweedRef, kindTableBucket, tb.Namespace)
		if err != nil {
			return ctrl.Result{}, err
		}
		if !permitted {
			r.setCondition(&tb, seaweedv1.TableBucketConditionClusterRefForbidden, metav1.ConditionTrue, "ReferenceGrantMissing",
				seaweedRefDeniedMessage(tb.Spec.SeaweedRef, kindTableBucket, tb.Namespace))
			tb.Status.Phase = seaweedv1.TableBucketPhasePending
			r.setCondition(&tb, seaweedv1.TableBucketConditionReady, metav1.ConditionFalse, "ReferenceGrantMissing",
				seaweedRefDeniedMessage(tb.Spec.SeaweedRef, kindTableBucket, tb.Namespace))
			if updateErr := r.Status().Update(ctx, &tb); updateErr != nil {
				return ctrl.Result{}, updateErr
			}
			return ctrl.Result{RequeueAfter: requeueAfterTransient}, nil
		}
		r.clearCondition(&tb, seaweedv1.TableBucketConditionClusterRefForbidden)

		owner, err := tableBucketConflict(ctx, r.Client, &tb, name)
		if err != nil {
			return ctrl.Result{}, err
		}
		if owner != nil {
			r.setCondition(&tb, seaweedv1.TableBucketConditionConflict, metav1.ConditionTrue, "NameClaimed",
				fmt.Sprintf("table bucket %q on Seaweed %s is already managed by TableBucket %s/%s",
					name, seaweedRefKey(tb.Spec.SeaweedRef, tb.Namespace), owner.Namespace, owner.Name))
			return r.failPhase(ctx, &tb, seaweedv1.TableBucketPhaseFailed, "Conflict",
				fmt.Sprintf("table bucket %q is already claimed by %s/%s", name, owner.Namespace, owner.Name))
		}
		r.clearCondition(&tb, seaweedv1.TableBucketConditionConflict)
	}

	var seaweed seaweedv1.Seaweed
	if err := r.Get(ctx, types.NamespacedName{Namespace: seaweedNS, Name: tb.Spec.SeaweedRef.Name}, &seaweed); err != nil {
		if apierrors.IsNotFound(err) {
			if handled, err := releaseFinalizerIfDeleting(ctx, r.Client, r.Recorder, &tb, TableBucketFinalizer, seaweedNS+"/"+tb.Spec.SeaweedRef.Name); handled {
				return ctrl.Result{}, err
			}
			r.setCondition(&tb, seaweedv1.TableBucketConditionClusterReachable, metav1.ConditionFalse, "ClusterRefNotFound",
				fmt.Sprintf("Seaweed %q not found in namespace %q", tb.Spec.SeaweedRef.Name, seaweedNS))
			tb.Status.Phase = seaweedv1.TableBucketPhasePending
			r.setCondition(&tb, seaweedv1.TableBucketConditionReady, metav1.ConditionFalse, "ClusterRefNotFound",
				fmt.Sprintf("Seaweed %q not found in namespace %q", tb.Spec.SeaweedRef.Name, seaweedNS))
			if updateErr := r.Status().Update(ctx, &tb); updateErr != nil {
				log.Error(updateErr, "status update")
			}
			return ctrl.Result{RequeueAfter: requeueAfterTransient}, nil
		}
		return ctrl.Result{}, err
	}
	r.setCondition(&tb, seaweedv1.TableBucketConditionClusterReachable, metav1.ConditionTrue, "Reachable", "")

	if tb.DeletionTimestamp.IsZero() && tb.Status.TableBucketName != "" && tb.Status.TableBucketName != name {
		return r.failPhase(ctx, &tb, seaweedv1.TableBucketPhaseFailed, "RenameNotSupported",
			fmt.Sprintf("table bucket name change from %q to %q is not supported", tb.Status.TableBucketName, name))
	}

	if !s3tables.IsValidBucketName(name) && tb.DeletionTimestamp.IsZero() {
		return r.failPhase(ctx, &tb, seaweedv1.TableBucketPhaseFailed, "InvalidName",
			fmt.Sprintf("table bucket name %q is not valid", name))
	}

	// Retain never talks to the cluster. Skip credential loading so a
	// malformed TLS Secret cannot trap the finalizer.
	if !tb.DeletionTimestamp.IsZero() && tb.Spec.ReclaimPolicy != seaweedv1.TableBucketReclaimDelete {
		return r.handleDeletion(ctx, &tb, nil)
	}

	masters := getMasterPeersString(&seaweed)
	filer := getFilerAddress(&seaweed)
	dialOption, _, err := loadSeaweedGrpcDialOption(ctx, r.Client, &seaweed)
	if err != nil {
		return ctrl.Result{}, err
	}
	admin, err := r.AdminFactory(masters, filer, dialOption, log)
	if err != nil {
		return ctrl.Result{}, err
	}
	defer closeTableBucketAdmin(admin, log)

	if !tb.DeletionTimestamp.IsZero() {
		return r.handleDeletion(ctx, &tb, admin)
	}

	if !controllerutil.ContainsFinalizer(&tb, TableBucketFinalizer) {
		controllerutil.AddFinalizer(&tb, TableBucketFinalizer)
		if err := r.Update(ctx, &tb); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{Requeue: true}, nil
	}

	return r.reconcileTableBucket(ctx, &tb, name, &seaweed, admin)
}

func (r *TableBucketReconciler) reconcileTableBucket(ctx context.Context, tb *seaweedv1.TableBucket, name string, seaweed *seaweedv1.Seaweed, admin TableBucketAdmin) (ctrl.Result, error) {
	log := r.Log.WithValues("tablebucket", types.NamespacedName{Namespace: tb.Namespace, Name: tb.Name})
	baseStatus := tb.Status.DeepCopy()

	got, err := admin.GetTableBucket(ctx, name)
	exists := err == nil && got != nil
	if err != nil && !errors.Is(err, ErrTableBucketNotFound) {
		if errors.Is(err, ErrTableBucketFormat) {
			return r.failPhase(ctx, tb, seaweedv1.TableBucketPhaseFailed, "FormatConflict", err.Error())
		}
		return r.failPhase(ctx, tb, seaweedv1.TableBucketPhaseFailed, "ExistsCheckFailed", err.Error())
	}

	// Never adopt. A bucket that exists while this CR has not recorded a
	// name was created by someone else — unless the create-time owner tag
	// matches this CR, which means our own create succeeded and the
	// following status write did not.
	if exists {
		owned, ownErr := tableBucketOwnedBy(ctx, admin, name, tb)
		if ownErr != nil {
			return r.failPhase(ctx, tb, seaweedv1.TableBucketPhaseFailed, "ExistsCheckFailed", ownErr.Error())
		}
		if !owned {
			r.setCondition(tb, seaweedv1.TableBucketConditionAlreadyExists, metav1.ConditionTrue, "AlreadyExists",
				fmt.Sprintf("a table bucket named %q already exists on cluster %q and was not created by this resource",
					name, tb.Spec.SeaweedRef.Name))
			return r.failPhase(ctx, tb, seaweedv1.TableBucketPhaseFailed, "TableBucketAlreadyExists",
				fmt.Sprintf("table bucket %q already exists; this resource does not adopt existing buckets", name))
		}
		if tb.Status.TableBucketName == "" {
			log.Info("recovering table bucket ownership from create-time tag", "name", name)
			tb.Status.TableBucketName = name
		}
	}

	if !exists {
		arn, createErr := admin.CreateTableBucket(ctx, name, string(tb.UID))
		switch {
		case createErr == nil:
			log.Info("created table bucket", "name", name, "arn", arn)
			tb.Status.TableBucketName = name
			tb.Status.ARN = arn
			// Persist the ownership claim before any later step so a
			// conflict on the final status write cannot lose it.
			if err := r.Status().Update(ctx, tb); err != nil {
				return ctrl.Result{}, err
			}
		case errors.Is(createErr, ErrTableBucketAlreadyExists):
			owned, ownErr := tableBucketOwnedBy(ctx, admin, name, tb)
			if ownErr != nil {
				return r.failPhase(ctx, tb, seaweedv1.TableBucketPhaseFailed, "ExistsCheckFailed", ownErr.Error())
			}
			if !owned {
				r.setCondition(tb, seaweedv1.TableBucketConditionAlreadyExists, metav1.ConditionTrue, "AlreadyExists",
					fmt.Sprintf("table bucket %q was created by another agent between exists check and create", name))
				return r.failPhase(ctx, tb, seaweedv1.TableBucketPhaseFailed, "TableBucketAlreadyExists", createErr.Error())
			}
			tb.Status.TableBucketName = name
		case errors.Is(createErr, ErrTableBucketFormat):
			return r.failPhase(ctx, tb, seaweedv1.TableBucketPhaseFailed, "FormatConflict", createErr.Error())
		default:
			return r.failPhase(ctx, tb, seaweedv1.TableBucketPhaseFailed, "CreateFailed", createErr.Error())
		}
		got, err = admin.GetTableBucket(ctx, name)
		if err != nil {
			return r.failPhase(ctx, tb, seaweedv1.TableBucketPhaseFailed, "GetFailed", err.Error())
		}
	}

	catalog, s3Endpoint, catalogOK := tableBucketClientEndpoints(seaweed)
	tb.Status.TableBucketName = name
	tb.Status.Warehouse = name
	if got != nil && got.ARN != "" {
		tb.Status.ARN = got.ARN
	}
	tb.Status.CatalogEndpoint = catalog
	tb.Status.S3Endpoint = s3Endpoint
	tb.Status.ObservedGeneration = tb.Generation
	r.clearCondition(tb, seaweedv1.TableBucketConditionAlreadyExists)
	r.clearCondition(tb, seaweedv1.TableBucketConditionDeleteBlocked)

	if !catalogOK {
		reason := "IcebergDisabled"
		msg := tableBucketCatalogUnavailableMessage(seaweed)
		if seaweed.Spec.Filer != nil && seaweed.Spec.Filer.Iceberg != nil && seaweed.Spec.Filer.Iceberg.Enabled {
			reason = "FilerS3Disabled"
		}
		r.setCondition(tb, seaweedv1.TableBucketConditionCatalogAvailable, metav1.ConditionFalse, reason, msg)
		tb.Status.Phase = seaweedv1.TableBucketPhasePending
		r.setCondition(tb, seaweedv1.TableBucketConditionReady, metav1.ConditionFalse, reason,
			"table bucket exists; Iceberg catalog is not served on the filer")
	} else {
		r.setCondition(tb, seaweedv1.TableBucketConditionCatalogAvailable, metav1.ConditionTrue, "Enabled", "")
		tb.Status.Phase = seaweedv1.TableBucketPhaseReady
		r.setCondition(tb, seaweedv1.TableBucketConditionReady, metav1.ConditionTrue, "Reconciled", "")
	}

	if !reflect.DeepEqual(*baseStatus, tb.Status) {
		if err := r.Status().Update(ctx, tb); err != nil {
			return ctrl.Result{}, err
		}
	}
	return ctrl.Result{RequeueAfter: r.ResyncInterval}, nil
}

func (r *TableBucketReconciler) handleDeletion(ctx context.Context, tb *seaweedv1.TableBucket, admin TableBucketAdmin) (ctrl.Result, error) {
	log := r.Log.WithValues("tablebucket", types.NamespacedName{Namespace: tb.Namespace, Name: tb.Name})

	if !controllerutil.ContainsFinalizer(tb, TableBucketFinalizer) {
		return ctrl.Result{}, nil
	}

	tb.Status.Phase = seaweedv1.TableBucketPhaseTerminating

	// Only delete a bucket this CR owns. Status.TableBucketName is empty
	// when creation was refused, so a conflicting CR cannot delete another
	// namespace's table bucket. The create-time owner tag covers the case
	// where create succeeded and the status write did not.
	owned := tb.Status.TableBucketName
	if owned == "" && tb.Spec.ReclaimPolicy == seaweedv1.TableBucketReclaimDelete && admin != nil {
		ok, ownErr := tableBucketOwnedBy(ctx, admin, tb.ResolvedName(), tb)
		if ownErr != nil && !errors.Is(ownErr, ErrTableBucketNotFound) {
			r.setCondition(tb, seaweedv1.TableBucketConditionReady, metav1.ConditionFalse, "DeleteFailed", ownErr.Error())
			if updateErr := r.Status().Update(ctx, tb); updateErr != nil {
				log.Error(updateErr, "status update during deletion")
			}
			return ctrl.Result{}, ownErr
		}
		if ok {
			owned = tb.ResolvedName()
		}
	}
	if tb.Spec.ReclaimPolicy == seaweedv1.TableBucketReclaimDelete && owned != "" {
		got, err := admin.GetTableBucket(ctx, owned)
		switch {
		case errors.Is(err, ErrTableBucketNotFound):
			// Already gone.
		case err != nil:
			r.setCondition(tb, seaweedv1.TableBucketConditionReady, metav1.ConditionFalse, "DeleteFailed", err.Error())
			if updateErr := r.Status().Update(ctx, tb); updateErr != nil {
				log.Error(updateErr, "status update during deletion")
			}
			return ctrl.Result{}, err
		default:
			// Re-check ownership: refuse to delete a bucket whose live
			// name does not match the name this CR recorded.
			if got != nil && got.Name != "" && got.Name != owned {
				r.setCondition(tb, seaweedv1.TableBucketConditionReady, metav1.ConditionFalse, "OwnershipMismatch",
					fmt.Sprintf("live table bucket name %q does not match owned name %q; refusing to delete", got.Name, owned))
				if updateErr := r.Status().Update(ctx, tb); updateErr != nil {
					log.Error(updateErr, "status update during deletion")
				}
				return ctrl.Result{RequeueAfter: requeueAfterTransient}, nil
			}
			ownedBySelf, ownErr := tableBucketOwnedBy(ctx, admin, owned, tb)
			if ownErr != nil && !errors.Is(ownErr, ErrTableBucketNotFound) {
				r.setCondition(tb, seaweedv1.TableBucketConditionReady, metav1.ConditionFalse, "DeleteFailed", ownErr.Error())
				if updateErr := r.Status().Update(ctx, tb); updateErr != nil {
					log.Error(updateErr, "status update during deletion")
				}
				return ctrl.Result{}, ownErr
			}
			if !ownedBySelf {
				r.setCondition(tb, seaweedv1.TableBucketConditionReady, metav1.ConditionFalse, "OwnershipMismatch",
					fmt.Sprintf("live table bucket %q is not tagged as created by this resource; refusing to delete", owned))
				if updateErr := r.Status().Update(ctx, tb); updateErr != nil {
					log.Error(updateErr, "status update during deletion")
				}
				return ctrl.Result{RequeueAfter: requeueAfterTransient}, nil
			}
			if err := admin.DeleteTableBucket(ctx, owned); err != nil && !errors.Is(err, ErrTableBucketNotFound) {
				if errors.Is(err, ErrTableBucketNotEmpty) {
					r.setCondition(tb, seaweedv1.TableBucketConditionDeleteBlocked, metav1.ConditionTrue, "NotEmpty",
						"table bucket still contains namespaces or tables; drop them or flip reclaimPolicy to Retain")
					if updateErr := r.Status().Update(ctx, tb); updateErr != nil {
						log.Error(updateErr, "status update during deletion")
					}
					return ctrl.Result{RequeueAfter: requeueAfterTransient}, nil
				}
				r.setCondition(tb, seaweedv1.TableBucketConditionReady, metav1.ConditionFalse, "DeleteFailed", err.Error())
				if updateErr := r.Status().Update(ctx, tb); updateErr != nil {
					log.Error(updateErr, "status update during deletion")
				}
				return ctrl.Result{}, err
			}
		}
	}

	controllerutil.RemoveFinalizer(tb, TableBucketFinalizer)
	if err := r.Update(ctx, tb); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{}, nil
}

func (r *TableBucketReconciler) failPhase(ctx context.Context, tb *seaweedv1.TableBucket, phase seaweedv1.TableBucketPhase, reason, message string) (ctrl.Result, error) {
	log := r.Log.WithValues("tablebucket", types.NamespacedName{Namespace: tb.Namespace, Name: tb.Name})
	log.Info("reconcile failed", "phase", phase, "reason", reason, "message", message)
	tb.Status.Phase = phase
	r.setCondition(tb, seaweedv1.TableBucketConditionReady, metav1.ConditionFalse, reason, message)
	if err := r.Status().Update(ctx, tb); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: requeueAfterTransient}, nil
}

func (r *TableBucketReconciler) setCondition(tb *seaweedv1.TableBucket, condType string, status metav1.ConditionStatus, reason, message string) {
	meta.SetStatusCondition(&tb.Status.Conditions, metav1.Condition{
		Type:               condType,
		Status:             status,
		ObservedGeneration: tb.Generation,
		Reason:             reason,
		Message:            message,
	})
}

func (r *TableBucketReconciler) clearCondition(tb *seaweedv1.TableBucket, condType string) {
	meta.RemoveStatusCondition(&tb.Status.Conditions, condType)
}

func tableBucketOwnedBy(ctx context.Context, admin TableBucketAdmin, name string, tb *seaweedv1.TableBucket) (bool, error) {
	if tb.UID == "" {
		return false, nil
	}
	tags, err := admin.ListTableBucketTags(ctx, name)
	if err != nil {
		return false, err
	}
	return tags[TableBucketOwnerUIDTag] == string(tb.UID), nil
}

func closeTableBucketAdmin(admin TableBucketAdmin, log logr.Logger) {
	closer, ok := admin.(interface{ Close() error })
	if !ok {
		return
	}
	if err := closer.Close(); err != nil {
		log.Error(err, "close table bucket admin")
	}
}

// SetupWithManager wires the reconciler into the manager.
func (r *TableBucketReconciler) SetupWithManager(mgr ctrl.Manager) error {
	if r.AdminFactory == nil {
		r.AdminFactory = NewSwadminTableBucketAdmin
	}
	return ctrl.NewControllerManagedBy(mgr).
		For(&seaweedv1.TableBucket{}).
		Complete(r)
}
