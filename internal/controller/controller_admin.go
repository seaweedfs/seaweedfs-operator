package controller

import (
	"context"

	"k8s.io/apimachinery/pkg/runtime"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	seaweedv1 "github.com/seaweedfs/seaweedfs-operator/api/v1"
	label "github.com/seaweedfs/seaweedfs-operator/internal/controller/label"
)

func (r *SeaweedReconciler) ensureAdminServers(ctx context.Context, seaweedCR *seaweedv1.Seaweed) (done bool, result ctrl.Result, err error) {
	_ = r.Log.WithValues("seaweed", seaweedCR.Name)

	if done, result, err = r.ensureAdminPeerService(seaweedCR); done {
		return
	}

	if done, result, err = r.ensureAdminService(seaweedCR); done {
		return
	}

	if done, result, err = r.ensureAdminStatefulSet(seaweedCR); done {
		return
	}

	if done, result, err = r.ensureAdminServiceMonitor(ctx, seaweedCR); done {
		return
	}

	return
}

// deleteAdminServers removes what ensureAdminServers created. The Ingress and
// ServiceMonitor are pruned with those of the other components.
func (r *SeaweedReconciler) deleteAdminServers(ctx context.Context, m *seaweedv1.Seaweed) error {
	name := m.Name + "-admin"
	if err := r.pruneOwned(ctx, m, &appsv1.StatefulSet{}, name); err != nil {
		return err
	}
	if err := r.pruneOwned(ctx, m, &corev1.Service{}, name); err != nil {
		return err
	}
	return r.pruneOwned(ctx, m, &corev1.Service{}, name+"-peer")
}

func (r *SeaweedReconciler) ensureAdminStatefulSet(seaweedCR *seaweedv1.Seaweed) (bool, ctrl.Result, error) {
	log := r.Log.WithValues("sw-admin-statefulset", seaweedCR.Name)

	adminStatefulSet := r.createAdminStatefulSet(seaweedCR)
	if err := controllerutil.SetControllerReference(seaweedCR, adminStatefulSet, r.Scheme); err != nil {
		return ReconcileResult(err)
	}
	_, err := r.CreateOrUpdate(adminStatefulSet, func(existing, desired runtime.Object) error {
		existingStatefulSet := existing.(*appsv1.StatefulSet)
		desiredStatefulSet := desired.(*appsv1.StatefulSet)

		existingStatefulSet.Spec.Replicas = desiredStatefulSet.Spec.Replicas
		mergePodTemplateMetadata(existingStatefulSet, &existingStatefulSet.Spec.Template, &desiredStatefulSet.Spec.Template)
		existingStatefulSet.Spec.Template.Spec = desiredStatefulSet.Spec.Template.Spec
		mergeUpdateStrategy(existingStatefulSet, desiredStatefulSet)

		return nil
	})
	log.Info("ensure admin stateful set " + adminStatefulSet.Name)
	return ReconcileResult(err)
}

func (r *SeaweedReconciler) ensureAdminPeerService(seaweedCR *seaweedv1.Seaweed) (bool, ctrl.Result, error) {
	log := r.Log.WithValues("sw-admin-peer-service", seaweedCR.Name)

	adminPeerService := r.createAdminPeerService(seaweedCR)
	if err := controllerutil.SetControllerReference(seaweedCR, adminPeerService, r.Scheme); err != nil {
		return ReconcileResult(err)
	}

	_, err := r.CreateOrUpdateService(adminPeerService)
	log.Info("ensure admin peer service " + adminPeerService.Name)

	return ReconcileResult(err)
}

func (r *SeaweedReconciler) ensureAdminService(seaweedCR *seaweedv1.Seaweed) (bool, ctrl.Result, error) {
	log := r.Log.WithValues("sw-admin-service", seaweedCR.Name)

	adminService := r.createAdminService(seaweedCR)
	if err := controllerutil.SetControllerReference(seaweedCR, adminService, r.Scheme); err != nil {
		return ReconcileResult(err)
	}
	_, err := r.CreateOrUpdateService(adminService)

	log.Info("ensure admin service " + adminService.Name)

	return ReconcileResult(err)
}

func (r *SeaweedReconciler) ensureAdminServiceMonitor(ctx context.Context, seaweedCR *seaweedv1.Seaweed) (bool, ctrl.Result, error) {
	return r.reconcileServiceMonitor(ctx, seaweedCR, seaweedCR.Spec.Admin.MetricsPort, r.createAdminServiceMonitor(seaweedCR))
}

func labelsForAdmin(name string) map[string]string {
	return map[string]string{
		label.ManagedByLabelKey: "seaweedfs-operator",
		label.NameLabelKey:      "seaweedfs",
		label.ComponentLabelKey: "admin",
		label.InstanceLabelKey:  name,
	}
}
