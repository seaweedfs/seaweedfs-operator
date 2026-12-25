package controller

import (
	"context"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	seaweedv1 "github.com/seaweedfs/seaweedfs-operator/api/v1"
	label "github.com/seaweedfs/seaweedfs-operator/internal/controller/label"
)

func (r *SeaweedReconciler) ensureWorkers(ctx context.Context, seaweedCR *seaweedv1.Seaweed) (done bool, result ctrl.Result, err error) {
	_ = r.Log.WithValues("seaweed", seaweedCR.Name)

	// Clean up resources left over from the StatefulSet era: the old
	// StatefulSet and the headless peer Service. Without this, upgrading
	// from a pre-Deployment operator version would leave duplicate worker
	// pods running (StatefulSet + Deployment both selecting on the same
	// labels), all registering with admin.
	if done, result, err = r.cleanupLegacyWorkerStatefulSet(ctx, seaweedCR); done {
		return
	}

	if done, result, err = r.ensureWorkerDeployment(ctx, seaweedCR); done {
		return
	}

	if seaweedCR.Spec.Worker.MetricsPort != nil {
		if done, result, err = r.ensureWorkerService(seaweedCR); done {
			return
		}
	}

	if done, result, err = r.ensureWorkerServiceMonitor(ctx, seaweedCR); done {
		return
	}

	return
}

// deleteWorkers removes what ensureWorkers created, and the StatefulSet and
// peer Service of the StatefulSet era. PersistentVolumeClaims are kept.
func (r *SeaweedReconciler) deleteWorkers(ctx context.Context, m *seaweedv1.Seaweed) error {
	name := m.Name + "-worker"
	for _, obj := range []client.Object{&appsv1.Deployment{}, &appsv1.StatefulSet{}, &corev1.Service{}} {
		if err := r.pruneOwned(ctx, m, obj, name); err != nil {
			return err
		}
	}
	return r.pruneOwned(ctx, m, &corev1.Service{}, name+"-peer")
}

func (r *SeaweedReconciler) ensureWorkerDeployment(ctx context.Context, seaweedCR *seaweedv1.Seaweed) (bool, ctrl.Result, error) {
	log := r.Log.WithValues("sw-worker-deployment", seaweedCR.Name)

	workerDeployment := r.createWorkerDeployment(seaweedCR)
	if err := controllerutil.SetControllerReference(seaweedCR, workerDeployment, r.Scheme); err != nil {
		return ReconcileResult(err)
	}
	_, err := r.CreateOrUpdateDeployment(workerDeployment)
	log.Info("ensure worker deployment " + workerDeployment.Name)
	return ReconcileResult(err)
}

// cleanupLegacyWorkerStatefulSet removes the StatefulSet + headless peer
// Service that earlier operator versions created for workers. Safe to call
// on every reconcile: deletes are issued only when the legacy objects
// still exist, so the steady-state pass stays read-only.
//
// When a delete actually fires (i.e. the resource existed), we return
// done=true with a short requeue so the API server can cascade the
// StatefulSet's pod deletions before ensureWorkerDeployment runs. Without
// the requeue, the new Deployment's selector briefly matches the
// terminating StatefulSet pods — the Deployment scopes its own status to
// its ReplicaSet so that part is fine, but those terminating pods keep
// registering with admin as duplicate workers until GC completes.
func (r *SeaweedReconciler) cleanupLegacyWorkerStatefulSet(ctx context.Context, seaweedCR *seaweedv1.Seaweed) (bool, ctrl.Result, error) {
	name := seaweedCR.Name + "-worker"

	sts := &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: seaweedCR.Namespace}}
	stsExisted, err := r.deleteIfExists(ctx, sts)
	if err != nil {
		return ReconcileResult(err)
	}

	peer := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: name + "-peer", Namespace: seaweedCR.Namespace}}
	peerExisted, err := r.deleteIfExists(ctx, peer)
	if err != nil {
		return ReconcileResult(err)
	}

	if stsExisted || peerExisted {
		return true, ctrl.Result{RequeueAfter: 2 * time.Second}, nil
	}
	return ReconcileResult(nil)
}

func (r *SeaweedReconciler) ensureWorkerService(seaweedCR *seaweedv1.Seaweed) (bool, ctrl.Result, error) {
	log := r.Log.WithValues("sw-worker-service", seaweedCR.Name)

	workerService := r.createWorkerService(seaweedCR)
	if err := controllerutil.SetControllerReference(seaweedCR, workerService, r.Scheme); err != nil {
		return ReconcileResult(err)
	}
	_, err := r.CreateOrUpdateService(workerService)

	log.Info("ensure worker service " + workerService.Name)

	return ReconcileResult(err)
}

func (r *SeaweedReconciler) ensureWorkerServiceMonitor(ctx context.Context, seaweedCR *seaweedv1.Seaweed) (bool, ctrl.Result, error) {
	return r.reconcileServiceMonitor(ctx, seaweedCR, seaweedCR.Spec.Worker.MetricsPort, r.createWorkerServiceMonitor(seaweedCR))
}

func labelsForWorker(name string) map[string]string {
	return map[string]string{
		label.ManagedByLabelKey: "seaweedfs-operator",
		label.NameLabelKey:      "seaweedfs",
		label.ComponentLabelKey: "worker",
		label.InstanceLabelKey:  name,
	}
}
