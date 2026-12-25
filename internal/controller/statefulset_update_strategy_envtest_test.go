package controller

import (
	"context"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	seaweedv1 "github.com/seaweedfs/seaweedfs-operator/api/v1"
)

func TestReconcile_StatefulSetUpdateStrategy(t *testing.T) {
	_, cli := mustEnvtest(t)
	ctx := context.Background()
	ns := newTestNamespace(t, ctx, cli, "strategy")
	t.Cleanup(func() {
		_ = cli.Delete(context.Background(), &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}})
	})

	concurrentStart := true
	diskCount := int32(1)
	storage := corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Gi")}}
	cr := &seaweedv1.Seaweed{
		ObjectMeta: metav1.ObjectMeta{Name: "sw", Namespace: ns},
		Spec: seaweedv1.SeaweedSpec{
			Image:                 "chrislusf/seaweedfs:latest",
			VolumeServerDiskCount: &diskCount,
			Master:                &seaweedv1.MasterSpec{Replicas: 1, ConcurrentStart: &concurrentStart},
			Volume: &seaweedv1.VolumeSpec{
				Replicas:           1,
				VolumeServerConfig: seaweedv1.VolumeServerConfig{ResourceRequirements: storage},
			},
			VolumeTopology: map[string]*seaweedv1.VolumeTopologySpec{
				"r1": {Replicas: 1, Rack: "r1", DataCenter: "dc1", VolumeServerConfig: seaweedv1.VolumeServerConfig{ResourceRequirements: storage}},
			},
			Filer: &seaweedv1.FilerSpec{Replicas: 1},
			Admin: &seaweedv1.AdminSpec{},
		},
	}
	if err := cli.Create(ctx, cr); err != nil {
		t.Fatalf("create Seaweed CR: %v", err)
	}
	key := types.NamespacedName{Namespace: ns, Name: cr.Name}
	r := &SeaweedReconciler{Client: cli, Log: logf.FromContext(ctx), Scheme: cli.Scheme()}
	reconcile := func() {
		t.Helper()
		for i := 0; i < 3; i++ {
			if _, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key}); err != nil {
				t.Fatalf("reconcile: %v", err)
			}
		}
	}
	names := []string{"sw-master", "sw-volume", "sw-volume-r1", "sw-filer", "sw-admin"}
	get := func(name string) *appsv1.StatefulSet {
		t.Helper()
		sts := &appsv1.StatefulSet{}
		if err := cli.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, sts); err != nil {
			t.Fatalf("get %s: %v", name, err)
		}
		return sts
	}
	update := func(mutate func(*seaweedv1.SeaweedSpec)) {
		t.Helper()
		if err := cli.Get(ctx, key, cr); err != nil {
			t.Fatal(err)
		}
		mutate(&cr.Spec)
		if err := cli.Update(ctx, cr); err != nil {
			t.Fatalf("update Seaweed CR: %v", err)
		}
		reconcile()
	}

	reconcile()
	templates := map[string]corev1.PodTemplateSpec{}
	for _, name := range names {
		sts := get(name)
		templates[name] = sts.Spec.Template
		// A partition set by hand stays while the strategy does not change.
		partition := int32(1)
		sts.Spec.UpdateStrategy.RollingUpdate.Partition = &partition
		if err := cli.Update(ctx, sts); err != nil {
			t.Fatalf("set partition on %s: %v", name, err)
		}
	}
	reconcile()
	for _, name := range names {
		if ru := get(name).Spec.UpdateStrategy.RollingUpdate; ru == nil || ru.Partition == nil || *ru.Partition != 1 {
			t.Errorf("%s: rollingUpdate = %v, want partition 1 kept", name, ru)
		}
	}

	update(func(s *seaweedv1.SeaweedSpec) { s.StatefulSetUpdateStrategy = appsv1.OnDeleteStatefulSetStrategyType })
	for _, name := range names {
		sts := get(name)
		if got := sts.Spec.UpdateStrategy.Type; got != appsv1.OnDeleteStatefulSetStrategyType {
			t.Errorf("%s: strategy = %s, want OnDelete", name, got)
		}
		if !apiequality.Semantic.DeepEqual(sts.Spec.Template, templates[name]) {
			t.Errorf("%s: pod template changed with the strategy", name)
		}
	}

	// A topology group's own strategy wins over the cluster's.
	update(func(s *seaweedv1.SeaweedSpec) {
		s.VolumeTopology["r1"].StatefulSetUpdateStrategy = appsv1.RollingUpdateStatefulSetStrategyType
	})
	if got := get("sw-volume-r1").Spec.UpdateStrategy.Type; got != appsv1.RollingUpdateStatefulSetStrategyType {
		t.Errorf("sw-volume-r1: strategy = %s, want RollingUpdate", got)
	}
	if got := get("sw-volume").Spec.UpdateStrategy.Type; got != appsv1.OnDeleteStatefulSetStrategyType {
		t.Errorf("sw-volume: strategy = %s, want OnDelete", got)
	}
}
