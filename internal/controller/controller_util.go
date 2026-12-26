package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"sync"

	monitorv1 "github.com/prometheus-operator/prometheus-operator/pkg/apis/monitoring/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/tools/record"
	"k8s.io/klog"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

// the following is adapted from tidb-operator/pkg/controller/generic_control.go

const (
	// LastAppliedPodTemplate is annotation key of the last applied pod template
	LastAppliedPodTemplate = "seaweedfs.com/last-applied-podtemplate"

	// LastAppliedConfigAnnotation is annotation key of last applied configuration
	LastAppliedConfigAnnotation = "seaweedfs.com/last-applied-configuration"

	// LastAppliedPodTemplateKeys is annotation key of the pod template labels
	// and annotations the operator rendered on its last write
	LastAppliedPodTemplateKeys = "seaweedfs.com/last-applied-podtemplate-keys"

	// LastAppliedServiceAnnotations is annotation key of the Service
	// annotation keys the operator rendered on its last write
	LastAppliedServiceAnnotations = "seaweedfs.com/last-applied-service-annotations"
)

// MergeFn is to resolve conflicts
type MergeFn func(existing, desired runtime.Object) error

// CreateOrUpdate ensures an object exists in the desired state for the
// controller. It reads first — a cache hit in production — and only issues a
// Create when the object is missing, so a converged cluster does not emit an
// AlreadyExists conflict per object per reconcile. When the object exists,
// mergeFn merges the desired changes into it and an Update is issued only if
// the merge changed anything.
func (r *SeaweedReconciler) CreateOrUpdate(obj runtime.Object, mergeFn MergeFn) (runtime.Object, error) {

	// controller-runtime/client will mutate the object pointer in-place,
	// to be consistent with other methods in our controller, we copy the object
	// to avoid the in-place mutation here and hereafter.
	desired := obj.DeepCopyObject().(client.Object)

	existing, err := r.EmptyClone(obj)
	if err != nil {
		return nil, err
	}
	getErr := r.Get(context.TODO(), client.ObjectKeyFromObject(desired), existing.(client.Object))
	if errors.IsNotFound(getErr) {
		createErr := r.Create(context.TODO(), desired)
		if !errors.IsAlreadyExists(createErr) {
			return desired, createErr
		}
		// Created concurrently, or the informer cache lagged a prior
		// create — re-read and fall through to the merge path.
		if err := r.Get(context.TODO(), client.ObjectKeyFromObject(desired), existing.(client.Object)); err != nil {
			return nil, err
		}
	} else if getErr != nil {
		return nil, getErr
	}

	mutated := existing.DeepCopyObject().(client.Object)
	// invoke mergeFn to mutate a copy of the existing object
	if err := mergeFn(mutated, desired); err != nil {
		return nil, err
	}

	// only issue an Update if the merge actually changed something
	if !apiequality.Semantic.DeepEqual(existing, mutated) {
		err := r.Update(context.TODO(), mutated)
		return mutated, err
	}

	return mutated, nil
}

// deleteIfExists issues a Delete only when the object exists, so reconciling
// an absent optional component costs a read — a cache hit in production —
// instead of emitting a NotFound error per pass. obj must have Name and
// Namespace set. It reports whether the object still existed, so callers can
// requeue and wait for deletion to finish.
func (r *SeaweedReconciler) deleteIfExists(ctx context.Context, obj client.Object) (existed bool, err error) {
	if err := r.Get(ctx, client.ObjectKeyFromObject(obj), obj); err != nil {
		return false, client.IgnoreNotFound(err)
	}
	return true, client.IgnoreNotFound(r.Delete(ctx, obj))
}

// pruneOwnedConfigMap deletes a generated ConfigMap that the current spec no
// longer calls for. It exists for the move from an inline config to a
// configSecret: the ConfigMap left behind is precisely the plaintext copy of
// the credentials that move is meant to get rid of, and it would otherwise
// survive in etcd until the Seaweed CR itself is deleted.
//
// Only a ConfigMap this CR controls is removed, so an unrelated object that
// happens to occupy the generated name is left alone — unlike the workloads
// deleteIfExists handles, this name is one the operator may never have
// claimed on this cluster.
//
// The UID precondition carries that ownership check through to the delete: if
// the object is replaced between the read and the write, the delete lands on a
// UID that no longer exists and fails instead of removing whatever now holds
// the name. A conflict is that outcome, not an error — the next reconcile
// reads the replacement and finds it is not ours. The precondition is
// deliberately not on resourceVersion, which would also fail on an unrelated
// edit and leave the plaintext ConfigMap in place.
func (r *SeaweedReconciler) pruneOwnedConfigMap(ctx context.Context, m metav1.Object, name string) error {
	return r.pruneOwned(ctx, m, &corev1.ConfigMap{}, name)
}

// pruneOwnedSecret is pruneOwnedConfigMap for a generated Secret — the
// security.toml one, once nothing is left to put in it.
func (r *SeaweedReconciler) pruneOwnedSecret(ctx context.Context, m metav1.Object, name string) error {
	return r.pruneOwned(ctx, m, &corev1.Secret{}, name)
}

func (r *SeaweedReconciler) pruneOwned(ctx context.Context, m metav1.Object, obj client.Object, name string) error {
	if err := r.Get(ctx, client.ObjectKey{Namespace: m.GetNamespace(), Name: name}, obj); err != nil {
		return client.IgnoreNotFound(err)
	}
	if !metav1.IsControlledBy(obj, m) {
		return nil
	}
	uid := obj.GetUID()
	err := r.Delete(ctx, obj, client.Preconditions{UID: &uid})
	if errors.IsConflict(err) {
		return nil
	}
	return client.IgnoreNotFound(err)
}

func (r *SeaweedReconciler) addSpecToAnnotation(d *appsv1.Deployment) error {
	b, err := json.Marshal(d.Spec.Template.Spec)
	if err != nil {
		return err
	}
	if d.Annotations == nil {
		d.Annotations = map[string]string{}
	}
	d.Annotations[LastAppliedPodTemplate] = string(b)
	return nil
}

func (r *SeaweedReconciler) CreateOrUpdateDeployment(deploy *appsv1.Deployment) (*appsv1.Deployment, error) {
	r.addSpecToAnnotation(deploy)
	result, err := r.CreateOrUpdate(deploy, func(existing, desired runtime.Object) error {
		existingDep := existing.(*appsv1.Deployment)
		desiredDep := desired.(*appsv1.Deployment)

		existingDep.Spec.Replicas = desiredDep.Spec.Replicas
		existingDep.Labels = desiredDep.Labels

		if existingDep.Annotations == nil {
			existingDep.Annotations = map[string]string{}
		}
		for k, v := range desiredDep.Annotations {
			existingDep.Annotations[k] = v
		}
		// only override the default strategy if it is explicitly set in the desiredDep
		if string(desiredDep.Spec.Strategy.Type) != "" {
			existingDep.Spec.Strategy.Type = desiredDep.Spec.Strategy.Type
			if existingDep.Spec.Strategy.RollingUpdate != nil {
				existingDep.Spec.Strategy.RollingUpdate = desiredDep.Spec.Strategy.RollingUpdate
			}
		}
		mergePodTemplateMetadata(existingDep, &existingDep.Spec.Template, &desiredDep.Spec.Template)
		// podSpec of deployment is hard to merge, use an annotation to assist
		if DeploymentPodSpecChanged(desiredDep, existingDep) {
			// Record last applied spec in favor of future equality check
			b, err := json.Marshal(desiredDep.Spec.Template.Spec)
			if err != nil {
				return err
			}
			existingDep.Annotations[LastAppliedConfigAnnotation] = string(b)
			existingDep.Spec.Template.Spec = desiredDep.Spec.Template.Spec
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result.(*appsv1.Deployment), err
}

func (r *SeaweedReconciler) CreateOrUpdateService(svc *corev1.Service) (*corev1.Service, error) {
	rendered, _ := json.Marshal(slices.Sorted(maps.Keys(svc.Annotations)))
	desired := svc.DeepCopy()
	desired.Annotations = mergeStringMaps(desired.Annotations, map[string]string{
		LastAppliedServiceAnnotations: string(rendered),
	})
	result, err := r.CreateOrUpdate(desired, func(existing, desired runtime.Object) error {
		existingSvc := existing.(*corev1.Service)
		desiredSvc := desired.(*corev1.Service)

		mergeServiceAnnotations(existingSvc, desiredSvc.Annotations)
		existingSvc.Labels = desiredSvc.Labels
		equal, err := ServiceEqual(desiredSvc, existingSvc)
		if err != nil {
			return err
		}
		if !equal {
			// record desiredSvc Spec in annotations in favor of future equality checks
			b, err := json.Marshal(desiredSvc.Spec)
			if err != nil {
				return err
			}
			existingSvc.Annotations[LastAppliedConfigAnnotation] = string(b)
			clusterIp := existingSvc.Spec.ClusterIP
			ports := existingSvc.Spec.Ports
			serviceType := existingSvc.Spec.Type

			existingSvc.Spec = desiredSvc.Spec
			existingSvc.Spec.ClusterIP = clusterIp

			// If the existed service and the desired service is NodePort or LoadBalancerType, we should keep the nodePort unchanged.
			if (serviceType == corev1.ServiceTypeNodePort || serviceType == corev1.ServiceTypeLoadBalancer) &&
				(desiredSvc.Spec.Type == corev1.ServiceTypeNodePort || desiredSvc.Spec.Type == corev1.ServiceTypeLoadBalancer) {
				for i, dport := range existingSvc.Spec.Ports {
					for _, eport := range ports {
						// Because the portName could be edited,
						// we use Port number to link the desired Service Port and the existed Service Port in the nested loop
						if dport.Port == eport.Port && dport.Protocol == eport.Protocol {
							dport.NodePort = eport.NodePort
							existingSvc.Spec.Ports[i] = dport
							break
						}
					}
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result.(*corev1.Service), nil
}

func (r *SeaweedReconciler) CreateOrUpdateIngress(ingress *networkingv1.Ingress) (*networkingv1.Ingress, error) {
	result, err := r.CreateOrUpdate(ingress, func(existing, desired runtime.Object) error {
		existingIngress := existing.(*networkingv1.Ingress)
		desiredIngress := desired.(*networkingv1.Ingress)

		if existingIngress.Annotations == nil {
			existingIngress.Annotations = map[string]string{}
		}
		for k, v := range desiredIngress.Annotations {
			existingIngress.Annotations[k] = v
		}
		existingIngress.Labels = desiredIngress.Labels
		equal, err := IngressEqual(desiredIngress, existingIngress)
		if err != nil {
			return err
		}
		if !equal {
			// record desiredIngress Spec in annotations in favor of future equality checks
			b, err := json.Marshal(desiredIngress.Spec)
			if err != nil {
				return err
			}
			existingIngress.Annotations[LastAppliedConfigAnnotation] = string(b)
			existingIngress.Spec = desiredIngress.Spec
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result.(*networkingv1.Ingress), nil
}

func (r *SeaweedReconciler) CreateOrUpdateConfigMap(configMap *corev1.ConfigMap) (*corev1.ConfigMap, error) {
	result, err := r.CreateOrUpdate(configMap, func(existing, desired runtime.Object) error {
		existingConfigMap := existing.(*corev1.ConfigMap)
		desiredConfigMap := desired.(*corev1.ConfigMap)

		if existingConfigMap.Annotations == nil {
			existingConfigMap.Annotations = map[string]string{}
		}
		for k, v := range desiredConfigMap.Annotations {
			existingConfigMap.Annotations[k] = v
		}
		existingConfigMap.Labels = desiredConfigMap.Labels
		existingConfigMap.Data = desiredConfigMap.Data
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result.(*corev1.ConfigMap), nil
}

func (r *SeaweedReconciler) CreateOrUpdateSecret(secret *corev1.Secret) (*corev1.Secret, error) {
	result, err := r.CreateOrUpdate(secret, func(existing, desired runtime.Object) error {
		existingSecret := existing.(*corev1.Secret)
		desiredSecret := desired.(*corev1.Secret)

		if existingSecret.Annotations == nil {
			existingSecret.Annotations = map[string]string{}
		}
		for k, v := range desiredSecret.Annotations {
			existingSecret.Annotations[k] = v
		}
		existingSecret.Labels = desiredSecret.Labels
		// Type is immutable, so it is left untouched on the existing object.
		existingSecret.Data = desiredSecret.Data
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result.(*corev1.Secret), nil
}

// CreateOrUpdateServiceMonitor upserts a ServiceMonitor, but treats a missing
// monitoring.coreos.com CRD as a soft no-op. This lets the operator run
// cleanly in clusters that do not have the Prometheus Operator installed
// (e.g. a fresh Kind cluster) while still emitting ServiceMonitors wherever
// the CRD is present.
//
// The result is cached after the first probe to avoid a per-reconcile
// discovery call. If the CRD is installed later, the operator must be
// restarted to pick it up — acceptable since installing Prometheus Operator
// is a cluster-level event users rarely do without some redeploy.
func (r *SeaweedReconciler) CreateOrUpdateServiceMonitor(serviceMonitor *monitorv1.ServiceMonitor) (*monitorv1.ServiceMonitor, error) {
	if !r.serviceMonitorCRDAvailable() {
		return nil, nil
	}

	result, err := r.CreateOrUpdate(serviceMonitor, func(existing, desired runtime.Object) error {
		existingServiceMonitor := existing.(*monitorv1.ServiceMonitor)
		desiredServiceMonitor := desired.(*monitorv1.ServiceMonitor)

		if existingServiceMonitor.Annotations == nil {
			existingServiceMonitor.Annotations = map[string]string{}
		}
		for k, v := range desiredServiceMonitor.Annotations {
			existingServiceMonitor.Annotations[k] = v
		}
		existingServiceMonitor.Labels = desiredServiceMonitor.Labels
		existingServiceMonitor.Spec = desiredServiceMonitor.Spec
		return nil
	})
	if err != nil {
		// Defensive: if discovery raced or the CRD was removed after our
		// probe, treat "no matches for kind" as non-fatal so the rest of
		// reconciliation can still make progress.
		if meta.IsNoMatchError(err) || runtime.IsNotRegisteredError(err) {
			r.markServiceMonitorUnavailable()
			klog.Warningf("ServiceMonitor CRD is no longer available; skipping metrics scrape config")
			return nil, nil
		}
		return nil, err
	}
	return result.(*monitorv1.ServiceMonitor), nil
}

// EmptyClone create an clone of the resource with the same name and namespace (if namespace-scoped), with other fields unset
func (r *SeaweedReconciler) EmptyClone(obj runtime.Object) (runtime.Object, error) {

	meta, ok := obj.(metav1.Object)
	if !ok {
		return nil, fmt.Errorf("Obj %v is not a metav1.Object, cannot call EmptyClone", obj)
	}

	gvk, err := r.InferObjectKind(obj)
	if err != nil {
		return nil, err
	}
	inst, err := r.Scheme.New(gvk)
	if err != nil {
		return nil, err
	}
	instMeta, ok := inst.(metav1.Object)
	if !ok {
		return nil, fmt.Errorf("New instatnce %v created from scheme is not a metav1.Object, EmptyClone failed", inst)
	}

	instMeta.SetName(meta.GetName())
	instMeta.SetNamespace(meta.GetNamespace())
	return inst, nil
}

// InferObjectKind infers the object kind
func (r *SeaweedReconciler) InferObjectKind(obj runtime.Object) (schema.GroupVersionKind, error) {
	gvks, _, err := r.Scheme.ObjectKinds(obj)
	if err != nil {
		return schema.GroupVersionKind{}, err
	}
	if len(gvks) != 1 {
		return schema.GroupVersionKind{}, fmt.Errorf("Object %v has ambigious GVK", obj)
	}
	return gvks[0], nil
}

// GetDeploymentLastAppliedPodTemplate set last applied pod template from Deployment's annotation
func GetDeploymentLastAppliedPodTemplate(dep *appsv1.Deployment) (*corev1.PodSpec, error) {
	applied, ok := dep.Annotations[LastAppliedPodTemplate]
	if !ok {
		return nil, fmt.Errorf("deployment:[%s/%s] not found spec's apply config", dep.GetNamespace(), dep.GetName())
	}
	podSpec := &corev1.PodSpec{}
	err := json.Unmarshal([]byte(applied), podSpec)
	if err != nil {
		return nil, err
	}
	return podSpec, nil
}

// DeploymentPodSpecChanged checks whether the new deployment differs with the old one's last-applied-config
func DeploymentPodSpecChanged(newDep *appsv1.Deployment, oldDep *appsv1.Deployment) bool {
	lastAppliedPodTemplate, err := GetDeploymentLastAppliedPodTemplate(oldDep)
	if err != nil {
		klog.Warningf("error get last-applied-config of deployment %s/%s: %v", oldDep.Namespace, oldDep.Name, err)
		return true
	}
	return !apiequality.Semantic.DeepEqual(newDep.Spec.Template.Spec, lastAppliedPodTemplate)
}

// ServiceEqual compares the new Service's spec with old Service's last applied config
func ServiceEqual(newSvc, oldSvc *corev1.Service) (bool, error) {
	oldSpec := corev1.ServiceSpec{}
	if lastAppliedConfig, ok := oldSvc.Annotations[LastAppliedConfigAnnotation]; ok {
		err := json.Unmarshal([]byte(lastAppliedConfig), &oldSpec)
		if err != nil {
			klog.Errorf("unmarshal ServiceSpec: [%s/%s]'s applied config failed,error: %v", oldSvc.GetNamespace(), oldSvc.GetName(), err)
			return false, err
		}
		return apiequality.Semantic.DeepEqual(oldSpec, newSvc.Spec), nil
	}
	return false, nil
}

func IngressEqual(newIngress, oldIngres *networkingv1.Ingress) (bool, error) {
	oldIngressSpec := networkingv1.IngressSpec{}
	if lastAppliedConfig, ok := oldIngres.Annotations[LastAppliedConfigAnnotation]; ok {
		err := json.Unmarshal([]byte(lastAppliedConfig), &oldIngressSpec)
		if err != nil {
			klog.Errorf("unmarshal IngressSpec: [%s/%s]'s applied config failed,error: %v", oldIngres.GetNamespace(), oldIngres.GetName(), err)
			return false, err
		}
		return apiequality.Semantic.DeepEqual(oldIngressSpec, newIngress.Spec), nil
	}
	return false, nil
}

// serviceMonitorCRDState caches the one-shot discovery result for the
// monitoring.coreos.com/v1 ServiceMonitor kind. We probe on first use from
// inside the reconcile loop — not at manager start — so a not-yet-installed
// Prometheus Operator during an upgrade does not crash the operator boot.
var (
	serviceMonitorCRDOnce      sync.Once
	serviceMonitorCRDAvailable bool
	serviceMonitorCRDMu        sync.RWMutex
)

func (r *SeaweedReconciler) serviceMonitorCRDAvailable() bool {
	serviceMonitorCRDOnce.Do(func() {
		available := r.probeServiceMonitorCRD()
		serviceMonitorCRDMu.Lock()
		serviceMonitorCRDAvailable = available
		serviceMonitorCRDMu.Unlock()
		if !available {
			klog.Warningf("monitoring.coreos.com/v1 ServiceMonitor CRD not found; ServiceMonitor creation will be skipped. Install the Prometheus Operator and restart the seaweed controller to enable metrics scraping.")
		}
	})
	serviceMonitorCRDMu.RLock()
	defer serviceMonitorCRDMu.RUnlock()
	return serviceMonitorCRDAvailable
}

func (r *SeaweedReconciler) markServiceMonitorUnavailable() {
	serviceMonitorCRDMu.Lock()
	defer serviceMonitorCRDMu.Unlock()
	serviceMonitorCRDAvailable = false
}

// probeServiceMonitorCRD attempts a List against the ServiceMonitor kind.
// A NoMatchError (returned by the RESTMapper when the kind is unknown)
// means the CRD is not installed. Any other error is treated as "unknown" —
// we default to true so a transient API issue does not permanently disable
// metrics scraping.
func (r *SeaweedReconciler) probeServiceMonitorCRD() bool {
	list := &monitorv1.ServiceMonitorList{}
	err := r.List(context.TODO(), list, &client.ListOptions{Limit: 1})
	if err == nil {
		return true
	}
	if meta.IsNoMatchError(err) || runtime.IsNotRegisteredError(err) {
		return false
	}
	klog.Warningf("ServiceMonitor CRD probe returned unexpected error (assuming available): %v", err)
	return true
}

// podTemplateKeys is the LastAppliedPodTemplateKeys record.
type podTemplateKeys struct {
	Labels      []string `json:"labels,omitempty"`
	Annotations []string `json:"annotations,omitempty"`
}

// mergePodTemplateMetadata applies the desired pod template labels and
// annotations to an existing workload the way kubectl apply does: keys the
// operator renders are overwritten, keys it rendered last time and no longer
// does are removed, and keys it never managed are left alone. That keeps the
// restart annotation kubectl rollout restart, Reloader and the Vault Secrets
// Operator stamp on the template from being reverted mid-roll. The rendered
// key set is recorded on the owning workload; without a record, nothing is
// removed.
func mergePodTemplateMetadata(owner metav1.Object, existing, desired *corev1.PodTemplateSpec) {
	var last podTemplateKeys
	if raw, ok := owner.GetAnnotations()[LastAppliedPodTemplateKeys]; ok {
		_ = json.Unmarshal([]byte(raw), &last)
	}

	annotations := mergeStringMaps(existing.Annotations, desired.Annotations)
	labels := mergeStringMaps(existing.Labels, desired.Labels)
	for _, k := range last.Annotations {
		if _, ok := desired.Annotations[k]; !ok {
			delete(annotations, k)
		}
	}
	for _, k := range last.Labels {
		if _, ok := desired.Labels[k]; !ok {
			delete(labels, k)
		}
	}

	existing.ObjectMeta = desired.ObjectMeta
	existing.Annotations = annotations
	existing.Labels = labels

	rendered, _ := json.Marshal(podTemplateKeys{
		Labels:      slices.Sorted(maps.Keys(desired.Labels)),
		Annotations: slices.Sorted(maps.Keys(desired.Annotations)),
	})
	owner.SetAnnotations(mergeStringMaps(owner.GetAnnotations(), map[string]string{
		LastAppliedPodTemplateKeys: string(rendered),
	}))
}

// mergeServiceAnnotations applies the rendered Service annotations the way
// mergePodTemplateMetadata does for pod templates: rendered keys are
// overwritten, keys rendered last time and no longer rendered are removed,
// and keys the operator never rendered are left alone. The caller records
// the rendered key set on the desired object under
// LastAppliedServiceAnnotations; without a record, nothing is removed.
func mergeServiceAnnotations(existing *corev1.Service, desired map[string]string) {
	var last []string
	if raw, ok := existing.Annotations[LastAppliedServiceAnnotations]; ok {
		if err := json.Unmarshal([]byte(raw), &last); err != nil {
			last = nil
		}
	}
	merged := mergeStringMaps(existing.Annotations, desired)
	for _, k := range last {
		if _, ok := desired[k]; !ok {
			delete(merged, k)
		}
	}
	existing.Annotations = merged
}

// releaseFinalizerIfDeleting drops finalizer from obj when obj is being deleted
// and the Seaweed cluster it refers to, cluster ("namespace/name"), no longer
// exists.
//
// A finalizer here exists to clean state out of that cluster. Once the cluster
// is gone there is nothing left to clean, and requeuing on the missing
// reference keeps the finalizer in place forever, so the object can never be
// deleted. Removing a cluster before the resources that reference it is an
// ordinary thing to do -- deleting a namespace does exactly that.
//
// The release is recorded as an Event on obj. Whatever reclaimPolicy asked for
// did not happen, and with the object about to disappear and the cluster
// already gone, the Event is the only trace left for an operator to find.
//
// Reports whether it handled obj; when true the caller returns immediately.
func releaseFinalizerIfDeleting(ctx context.Context, c client.Client, recorder record.EventRecorder, obj client.Object, finalizer, cluster string) (bool, error) {
	if obj.GetDeletionTimestamp().IsZero() {
		return false, nil
	}
	if !controllerutil.RemoveFinalizer(obj, finalizer) {
		return true, nil
	}
	if err := c.Update(ctx, obj); err != nil {
		return true, err
	}
	recordFinalizerReleased(recorder, obj, cluster)
	return true, nil
}

// recordFinalizerReleased emits the Event that records obj's finalizer being
// released because cluster no longer exists. Tests leave the recorder nil.
func recordFinalizerReleased(recorder record.EventRecorder, obj runtime.Object, cluster string) {
	if recorder == nil {
		return
	}
	recorder.Eventf(obj, corev1.EventTypeWarning, "FinalizerReleased",
		"Seaweed cluster %q no longer exists; finalizer released without cleaning up cluster state", cluster)
}

// provisionedName returns the name recorded in status once a resource has been
// provisioned, else the spec-derived fallback. Deletion must target what was
// actually created: spec.name may since have been set to a value the reconciler
// refused as a rename, and that name was never provisioned.
//
// The fallback is deliberate, not a gap in ownership. IAM users and policies
// are owned by name -- a CR adopts an existing one of its name on first
// reconcile, with no opt-in -- so a CR that never recorded a name still
// manages the one it names, and CreateUser may well have succeeded before the
// status write failed. Bucket differs: it gates adoption behind
// spec.adoptExisting and so refuses to delete when status is empty.
func provisionedName(recorded, fallback string) string {
	if recorded != "" {
		return recorded
	}
	return fallback
}

// statefulSetUpdateStrategy renders spec.statefulSetUpdateStrategy. Any value
// but OnDelete means RollingUpdate.
func statefulSetUpdateStrategy(t appsv1.StatefulSetUpdateStrategyType) appsv1.StatefulSetUpdateStrategy {
	if t == appsv1.OnDeleteStatefulSetStrategyType {
		return appsv1.StatefulSetUpdateStrategy{Type: t}
	}
	partition := int32(0)
	return appsv1.StatefulSetUpdateStrategy{
		Type:          appsv1.RollingUpdateStatefulSetStrategyType,
		RollingUpdate: &appsv1.RollingUpdateStatefulSetStrategy{Partition: &partition},
	}
}

// mergeUpdateStrategy applies a changed strategy type. A partition set on the
// live StatefulSet stays while the type does not change.
func mergeUpdateStrategy(existing, desired *appsv1.StatefulSet) {
	if existing.Spec.UpdateStrategy.Type != desired.Spec.UpdateStrategy.Type {
		existing.Spec.UpdateStrategy = desired.Spec.UpdateStrategy
	}
}
