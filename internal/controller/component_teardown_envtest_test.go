package controller

import (
	"context"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	seaweedv1 "github.com/seaweedfs/seaweedfs-operator/api/v1"
)

func TestReconcile_RemovedAdminAndWorker(t *testing.T) {
	_, cli := mustEnvtest(t)
	ctx := context.Background()
	ns := newTestNamespace(t, ctx, cli, "teardown")
	t.Cleanup(func() {
		_ = cli.Delete(context.Background(), &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}})
	})

	concurrentStart := true
	diskCount, metricsPort := int32(1), int32(9327)
	cr := &seaweedv1.Seaweed{
		ObjectMeta: metav1.ObjectMeta{Name: "sw", Namespace: ns},
		Spec: seaweedv1.SeaweedSpec{
			Image:                 "chrislusf/seaweedfs:latest",
			VolumeServerDiskCount: &diskCount,
			Master:                &seaweedv1.MasterSpec{Replicas: 1, ConcurrentStart: &concurrentStart},
			Volume: &seaweedv1.VolumeSpec{Replicas: 1, VolumeServerConfig: seaweedv1.VolumeServerConfig{
				ResourceRequirements: corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Gi")}},
			}},
			Admin:  &seaweedv1.AdminSpec{},
			Worker: &seaweedv1.WorkerSpec{Replicas: 1, MetricsPort: &metricsPort},
		},
	}
	if err := cli.Create(ctx, cr); err != nil {
		t.Fatalf("create Seaweed CR: %v", err)
	}
	// Objects of the same names that the CR does not control stay.
	other := &seaweedv1.Seaweed{
		ObjectMeta: metav1.ObjectMeta{Name: "other", Namespace: ns},
		Spec:       *cr.Spec.DeepCopy(),
	}
	other.Spec.Admin, other.Spec.Worker = nil, nil
	foreign := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: "other-admin", Namespace: ns},
		Spec:       corev1.ServiceSpec{Ports: []corev1.ServicePort{{Port: 80}}},
	}
	for _, obj := range []client.Object{other, foreign} {
		if err := cli.Create(ctx, obj); err != nil {
			t.Fatalf("create %s: %v", obj.GetName(), err)
		}
	}

	r := &SeaweedReconciler{Client: cli, Log: logf.FromContext(ctx), Scheme: cli.Scheme()}
	reconcile := func(name string) {
		t.Helper()
		for i := 0; i < 3; i++ {
			if _, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Namespace: ns, Name: name}}); err != nil {
				t.Fatalf("reconcile %s: %v", name, err)
			}
		}
	}
	objects := []struct {
		name string
		obj  client.Object
	}{
		{"sw-admin", &appsv1.StatefulSet{}},
		{"sw-admin", &corev1.Service{}},
		{"sw-admin-peer", &corev1.Service{}},
		{"sw-worker", &appsv1.Deployment{}},
		{"sw-worker", &corev1.Service{}},
	}
	exists := func(name string, obj client.Object) bool {
		t.Helper()
		err := cli.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, obj)
		if err != nil && !apierrors.IsNotFound(err) {
			t.Fatal(err)
		}
		return err == nil
	}

	reconcile("sw")
	for _, o := range objects {
		if !exists(o.name, o.obj) {
			t.Fatalf("%T %s was not created", o.obj, o.name)
		}
	}

	if err := cli.Get(ctx, client.ObjectKeyFromObject(cr), cr); err != nil {
		t.Fatal(err)
	}
	cr.Spec.Admin, cr.Spec.Worker = nil, nil
	// No master gets ready here, so from now on every pass waits for them.
	cr.Spec.Master.ConcurrentStart = nil
	if err := cli.Update(ctx, cr); err != nil {
		t.Fatalf("update Seaweed CR: %v", err)
	}
	reconcile("sw")
	for _, o := range objects {
		if exists(o.name, o.obj) {
			t.Errorf("%T %s is still there", o.obj, o.name)
		}
	}

	reconcile("other")
	if !exists("other-admin", &corev1.Service{}) {
		t.Error("a Service that the CR does not control was deleted")
	}
}
