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
	"sort"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"

	seaweedv1 "github.com/seaweedfs/seaweedfs-operator/api/v1"
)

// topologyOnlySeaweed returns a CR whose volume servers live entirely in
// spec.volumeTopology — the shape the relaxed webhook now admits.
func topologyOnlySeaweed() *seaweedv1.Seaweed {
	return &seaweedv1.Seaweed{
		ObjectMeta: metav1.ObjectMeta{Name: "test", Namespace: "default", UID: "uid-1"},
		Spec: seaweedv1.SeaweedSpec{
			Image:  "seaweedfs/seaweedfs:latest",
			Master: &seaweedv1.MasterSpec{Replicas: 1},
			VolumeTopology: map[string]*seaweedv1.VolumeTopologySpec{
				"dc1": {
					Replicas:   1,
					Rack:       "r1",
					DataCenter: "dc1",
					VolumeServerConfig: seaweedv1.VolumeServerConfig{
						ResourceRequirements: corev1.ResourceRequirements{
							Requests: corev1.ResourceList{
								corev1.ResourceStorage: resource.MustParse("1Gi"),
							},
						},
					},
				},
			},
		},
	}
}

// controllerRef returns the owner reference the operator stamps on every
// object it reconciles for m.
func controllerRef(m *seaweedv1.Seaweed, kind string) metav1.OwnerReference {
	return metav1.OwnerReference{
		APIVersion: seaweedv1.GroupVersion.String(),
		Kind:       "Seaweed",
		Name:       m.Name,
		UID:        m.UID,
		Controller: ptr.To(true),
	}
}

// flatVolumeService renders one of the Services the flat volume path used to
// own, labelled and owned the way ensureVolumeServerService leaves them.
func flatVolumeService(name, namespace string, uid types.UID) *corev1.Service {
	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
			Labels:    labelsForVolumeServer("test"),
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: seaweedv1.GroupVersion.String(),
				Kind:       "Seaweed",
				Name:       "test",
				UID:        uid,
				Controller: ptr.To(true),
			}},
		},
	}
}

// flatVolumeSTS is the legacy <name>-volume StatefulSet as the flat path left
// it, owned by m.
func flatVolumeSTS(m *seaweedv1.Seaweed, replicas int32) *appsv1.StatefulSet {
	return &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:            m.Name + "-volume",
			Namespace:       m.Namespace,
			OwnerReferences: []metav1.OwnerReference{controllerRef(m, "StatefulSet")},
		},
		Spec: appsv1.StatefulSetSpec{Replicas: ptr.To(replicas)},
	}
}

// seedReadyTopologySTS installs a converged <name>-volume-<group> StatefulSet
// built from the controller's own desired object — matching claim templates
// are required, since reconcileVolumeClaimTemplates deletes and recreates the
// set on mismatch — then marked fully ready so the retirement gate opens.
func seedReadyTopologySTS(t *testing.T, ctx context.Context, r *SeaweedReconciler, m *seaweedv1.Seaweed, group string) {
	t.Helper()
	sts := r.createVolumeServerTopologyStatefulSet(m, group, m.Spec.VolumeTopology[group])
	sts.OwnerReferences = []metav1.OwnerReference{controllerRef(m, "StatefulSet")}
	if err := r.Create(ctx, sts); err != nil {
		t.Fatalf("create topology StatefulSet: %v", err)
	}
	replicas := ptr.Deref(sts.Spec.Replicas, 0)
	sts.Status.ReadyReplicas = replicas
	sts.Status.UpdatedReplicas = replicas
	sts.Status.ObservedGeneration = sts.Generation
	if err := r.Status().Update(ctx, sts); err != nil {
		t.Fatalf("mark topology StatefulSet ready: %v", err)
	}
}

// flatDaemonSetWithPod builds the legacy DaemonSet and one of its pods the
// way the DaemonSet controller leaves them: the pod is controlled by the
// DaemonSet and registers with the master as <podIP>:8444.
func flatDaemonSetWithPod(m *seaweedv1.Seaweed, podName, podIP string) (*appsv1.DaemonSet, *corev1.Pod) {
	ds := &appsv1.DaemonSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:            m.Name + "-volume",
			Namespace:       m.Namespace,
			UID:             "ds-uid-1",
			OwnerReferences: []metav1.OwnerReference{controllerRef(m, "DaemonSet")},
		},
	}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      podName,
			Namespace: m.Namespace,
			Labels:    labelsForVolumeServer(m.Name),
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1",
				Kind:       "DaemonSet",
				Name:       ds.Name,
				UID:        ds.UID,
				Controller: ptr.To(true),
			}},
		},
		Status: corev1.PodStatus{PodIP: podIP},
	}
	return ds, pod
}

// Once volumeTopology takes over, a leftover flat StatefulSet must be drained
// and removed rather than orphaned. The drain is gated twice: the topology
// groups must have ready capacity first, then the master's volume counts
// decide which flat servers may go — populated ones are evacuated in the
// background and only confirmed-empty servers are scaled away.
func TestEnsureVolumeServersTopologyRetiresFlatWorkload(t *testing.T) {
	m := topologyOnlySeaweed()
	ctx := context.Background()

	t.Run("flat set is held until topology replicas are ready", func(t *testing.T) {
		fa := &fakeVolumeAdmin{counts: map[string]int{
			volumeServerNodeAddress(m, 0): 0,
			volumeServerNodeAddress(m, 1): 0,
		}}
		r := newEvacTestReconciler(t, fa,
			m,
			flatVolumeSTS(m, 2),
			flatVolumeService("test-volume-peer", "default", m.UID),
		)

		done, _, err := r.ensureVolumeServers(ctx, m)
		if err != nil {
			t.Fatalf("ensureVolumeServers: %v", err)
		}
		if !done {
			t.Fatal("expected a hold while topology capacity is pending")
		}

		// The topology StatefulSet exists (created this pass) but reports no
		// ready replicas, so the flat set — even fully drained — must stay.
		flatSTS := &appsv1.StatefulSet{}
		if err := r.Get(ctx, types.NamespacedName{Namespace: "default", Name: "test-volume"}, flatSTS); err != nil {
			t.Fatalf("flat StatefulSet must be kept until topology is ready: %v", err)
		}
		if got := ptr.Deref(flatSTS.Spec.Replicas, 0); got != 2 {
			t.Fatalf("flat replicas = %d, want 2 held for missing capacity", got)
		}
	})

	t.Run("populated flat set is held and evacuated", func(t *testing.T) {
		fa := &fakeVolumeAdmin{counts: map[string]int{
			volumeServerNodeAddress(m, 0): 4,
			volumeServerNodeAddress(m, 1): 7,
		}}
		r := newEvacTestReconciler(t, fa,
			m,
			flatVolumeSTS(m, 2),
			flatVolumeService("test-volume-peer", "default", m.UID),
			flatVolumeService("test-volume-0", "default", m.UID),
			flatVolumeService("test-volume-1", "default", m.UID),
		)
		seedReadyTopologySTS(t, ctx, r, m, "dc1")

		done, _, err := r.ensureVolumeServers(ctx, m)
		if err != nil {
			t.Fatalf("ensureVolumeServers: %v", err)
		}
		if !done {
			t.Fatal("expected the drain hold to stop reconciliation")
		}

		// The flat set stays at full size while its servers hold data...
		flatSTS := &appsv1.StatefulSet{}
		if err := r.Get(ctx, types.NamespacedName{Namespace: "default", Name: "test-volume"}, flatSTS); err != nil {
			t.Fatalf("flat StatefulSet must be kept while draining: %v", err)
		}
		if got := ptr.Deref(flatSTS.Spec.Replicas, 0); got != 2 {
			t.Fatalf("flat replicas = %d, want 2 held while draining", got)
		}
		// ...and the highest populated server is being evacuated. Its
		// Services must also stay up — the pod's registered peer DNS name
		// is how the evacuation traffic reaches it.
		waitForEvacuation(t, fa, volumeServerNodeAddress(m, 1))
		for _, svc := range []string{"test-volume-peer", "test-volume-0", "test-volume-1"} {
			if err := r.Get(ctx, types.NamespacedName{Namespace: "default", Name: svc}, &corev1.Service{}); err != nil {
				t.Fatalf("flat service %s removed while workload still draining: %v", svc, err)
			}
		}
	})

	t.Run("drained flat set and its services are removed", func(t *testing.T) {
		fa := &fakeVolumeAdmin{counts: map[string]int{
			volumeServerNodeAddress(m, 0): 0,
			volumeServerNodeAddress(m, 1): 0,
		}}
		r := newEvacTestReconciler(t, fa,
			m,
			flatVolumeSTS(m, 2),
			flatVolumeService("test-volume-peer", "default", m.UID),
			flatVolumeService("test-volume-0", "default", m.UID),
			flatVolumeService("test-volume-1", "default", m.UID),
		)
		seedReadyTopologySTS(t, ctx, r, m, "dc1")

		done, _, err := r.ensureVolumeServers(ctx, m)
		if err != nil {
			t.Fatalf("ensureVolumeServers: %v", err)
		}
		if !done {
			t.Fatal("expected a requeue while the drained StatefulSet is removed")
		}
		if err := r.Get(ctx, types.NamespacedName{Namespace: "default", Name: "test-volume"}, &appsv1.StatefulSet{}); !apierrors.IsNotFound(err) {
			t.Fatalf("flat StatefulSet should be deleted once drained, got err=%v", err)
		}

		// Second pass: workload is gone, so the flat Services are pruned.
		done, _, err = r.ensureVolumeServers(ctx, m)
		if err != nil {
			t.Fatalf("ensureVolumeServers: %v", err)
		}
		if done {
			t.Fatal("expected reconciliation to finish once nothing flat remains")
		}
		for _, svc := range []string{"test-volume-peer", "test-volume-0", "test-volume-1"} {
			if err := r.Get(ctx, types.NamespacedName{Namespace: "default", Name: svc}, &corev1.Service{}); !apierrors.IsNotFound(err) {
				t.Fatalf("flat service %s should be pruned, got err=%v", svc, err)
			}
		}

		// The topology resources must survive the flat prune.
		for _, svc := range []string{"test-volume-dc1-peer", "test-volume-dc1-0"} {
			if err := r.Get(ctx, types.NamespacedName{Namespace: "default", Name: svc}, &corev1.Service{}); err != nil {
				t.Fatalf("topology service %s must not be pruned: %v", svc, err)
			}
		}
	})

	t.Run("partial drain removes only confirmed-empty ordinals", func(t *testing.T) {
		fa := &fakeVolumeAdmin{counts: map[string]int{
			volumeServerNodeAddress(m, 0): 3, // still populated
			volumeServerNodeAddress(m, 1): 0, // drained
		}}
		r := newEvacTestReconciler(t, fa,
			m,
			flatVolumeSTS(m, 2),
		)
		seedReadyTopologySTS(t, ctx, r, m, "dc1")

		done, _, err := r.ensureVolumeServers(ctx, m)
		if err != nil {
			t.Fatalf("ensureVolumeServers: %v", err)
		}
		if !done {
			t.Fatal("expected a requeue while the remaining server drains")
		}
		flatSTS := &appsv1.StatefulSet{}
		if err := r.Get(ctx, types.NamespacedName{Namespace: "default", Name: "test-volume"}, flatSTS); err != nil {
			t.Fatalf("flat StatefulSet: %v", err)
		}
		if got := ptr.Deref(flatSTS.Spec.Replicas, 0); got != 1 {
			t.Fatalf("flat replicas = %d, want 1 (drained ordinal removed)", got)
		}
		waitForEvacuation(t, fa, volumeServerNodeAddress(m, 0))
	})

	t.Run("workload not owned by this CR is left alone", func(t *testing.T) {
		foreignSTS := flatVolumeSTS(m, 2)
		foreignSTS.OwnerReferences = nil
		r := newEvacTestReconciler(t, &fakeVolumeAdmin{}, m, foreignSTS)
		seedReadyTopologySTS(t, ctx, r, m, "dc1")

		if _, _, err := r.ensureVolumeServers(ctx, m); err != nil {
			t.Fatalf("ensureVolumeServers: %v", err)
		}
		got := &appsv1.StatefulSet{}
		if err := r.Get(ctx, types.NamespacedName{Namespace: "default", Name: "test-volume"}, got); err != nil {
			t.Fatalf("unowned StatefulSet must not be deleted: %v", err)
		}
		if replicas := ptr.Deref(got.Spec.Replicas, 0); replicas != 2 {
			t.Fatalf("unowned StatefulSet scaled to %d, want untouched 2", replicas)
		}
	})

	t.Run("populated flat DaemonSet is held and evacuated", func(t *testing.T) {
		ds, pod := flatDaemonSetWithPod(m, "test-volume-abcde", "10.0.0.5")
		fa := &fakeVolumeAdmin{counts: map[string]int{
			"10.0.0.5:8444": 6,
		}}
		r := newEvacTestReconciler(t, fa, m, ds, pod)
		seedReadyTopologySTS(t, ctx, r, m, "dc1")

		done, _, err := r.ensureVolumeServers(ctx, m)
		if err != nil {
			t.Fatalf("ensureVolumeServers: %v", err)
		}
		if !done {
			t.Fatal("expected the DaemonSet drain to hold reconciliation")
		}
		if err := r.Get(ctx, types.NamespacedName{Namespace: "default", Name: "test-volume"}, &appsv1.DaemonSet{}); err != nil {
			t.Fatalf("DaemonSet must be kept while its server holds volumes: %v", err)
		}
		waitForEvacuation(t, fa, "10.0.0.5:8444")
	})

	t.Run("drained flat DaemonSet is removed", func(t *testing.T) {
		ds, pod := flatDaemonSetWithPod(m, "test-volume-abcde", "10.0.0.5")
		fa := &fakeVolumeAdmin{counts: map[string]int{
			"10.0.0.5:8444": 0,
		}}
		r := newEvacTestReconciler(t, fa, m, ds, pod)
		seedReadyTopologySTS(t, ctx, r, m, "dc1")

		done, _, err := r.ensureVolumeServers(ctx, m)
		if err != nil {
			t.Fatalf("ensureVolumeServers: %v", err)
		}
		if !done {
			t.Fatal("expected a requeue while the drained DaemonSet is removed")
		}
		if err := r.Get(ctx, types.NamespacedName{Namespace: "default", Name: "test-volume"}, &appsv1.DaemonSet{}); !apierrors.IsNotFound(err) {
			t.Fatalf("flat DaemonSet should be deleted once drained, got err=%v", err)
		}
	})

	t.Run("DaemonSet pod without an IP holds removal", func(t *testing.T) {
		// A live or terminating pod with no PodIP cannot be confirmed empty
		// by the master — its hostPath may still hold populated volumes.
		ds, pod := flatDaemonSetWithPod(m, "test-volume-abcde", "")
		pod.Status.Phase = corev1.PodPending
		r := newEvacTestReconciler(t, &fakeVolumeAdmin{}, m, ds, pod)
		seedReadyTopologySTS(t, ctx, r, m, "dc1")

		done, _, err := r.ensureVolumeServers(ctx, m)
		if err != nil {
			t.Fatalf("ensureVolumeServers: %v", err)
		}
		if !done {
			t.Fatal("expected the unknown pod state to hold reconciliation")
		}
		if err := r.Get(ctx, types.NamespacedName{Namespace: "default", Name: "test-volume"}, &appsv1.DaemonSet{}); err != nil {
			t.Fatalf("DaemonSet must be kept while a live pod has no IP: %v", err)
		}
	})

	t.Run("finished DaemonSet pod without an IP is ignored", func(t *testing.T) {
		ds, pod := flatDaemonSetWithPod(m, "test-volume-abcde", "")
		pod.Status.Phase = corev1.PodSucceeded
		r := newEvacTestReconciler(t, &fakeVolumeAdmin{}, m, ds, pod)
		seedReadyTopologySTS(t, ctx, r, m, "dc1")

		done, _, err := r.ensureVolumeServers(ctx, m)
		if err != nil {
			t.Fatalf("ensureVolumeServers: %v", err)
		}
		if !done {
			t.Fatal("expected a requeue while the DaemonSet is removed")
		}
		if err := r.Get(ctx, types.NamespacedName{Namespace: "default", Name: "test-volume"}, &appsv1.DaemonSet{}); !apierrors.IsNotFound(err) {
			t.Fatalf("flat DaemonSet should be deleted once its pod is finished, got err=%v", err)
		}
	})

	t.Run("topology mid-rollout holds flat retirement", func(t *testing.T) {
		// ReadyReplicas can still describe the old revision; a group whose
		// template is rolling out is not usable replacement capacity.
		fa := &fakeVolumeAdmin{counts: map[string]int{
			volumeServerNodeAddress(m, 0): 0,
		}}
		r := newEvacTestReconciler(t, fa, m, flatVolumeSTS(m, 1))
		seedReadyTopologySTS(t, ctx, r, m, "dc1")
		sts := &appsv1.StatefulSet{}
		if err := r.Get(ctx, types.NamespacedName{Namespace: "default", Name: "test-volume-dc1"}, sts); err != nil {
			t.Fatalf("get topology StatefulSet: %v", err)
		}
		sts.Status.UpdatedReplicas = 0 // rolling update in progress
		if err := r.Status().Update(ctx, sts); err != nil {
			t.Fatalf("mark topology StatefulSet rolling: %v", err)
		}

		done, _, err := r.ensureVolumeServers(ctx, m)
		if err != nil {
			t.Fatalf("ensureVolumeServers: %v", err)
		}
		if !done {
			t.Fatal("expected a hold while the topology group rolls out")
		}
		flat := &appsv1.StatefulSet{}
		if err := r.Get(ctx, types.NamespacedName{Namespace: "default", Name: "test-volume"}, flat); err != nil {
			t.Fatalf("flat StatefulSet must be kept while topology rolls out: %v", err)
		}
	})

	t.Run("OnDelete topology on an older revision retires the flat set", func(t *testing.T) {
		md := m.DeepCopy()
		md.Spec.VolumeTopology["dc1"].StatefulSetUpdateStrategy = appsv1.OnDeleteStatefulSetStrategyType
		fa := &fakeVolumeAdmin{counts: map[string]int{
			volumeServerNodeAddress(md, 0): 0,
		}}
		r := newEvacTestReconciler(t, fa, md, flatVolumeSTS(md, 1))
		seedReadyTopologySTS(t, ctx, r, md, "dc1")
		sts := &appsv1.StatefulSet{}
		if err := r.Get(ctx, types.NamespacedName{Namespace: "default", Name: "test-volume-dc1"}, sts); err != nil {
			t.Fatalf("get topology StatefulSet: %v", err)
		}
		sts.Status.UpdatedReplicas = 0 // pods wait for a manual delete
		if err := r.Status().Update(ctx, sts); err != nil {
			t.Fatalf("mark topology StatefulSet outdated: %v", err)
		}

		if _, _, err := r.ensureVolumeServers(ctx, md); err != nil {
			t.Fatalf("ensureVolumeServers: %v", err)
		}
		if err := r.Get(ctx, types.NamespacedName{Namespace: "default", Name: "test-volume"}, &appsv1.StatefulSet{}); !apierrors.IsNotFound(err) {
			t.Fatalf("flat StatefulSet should be deleted once drained, got err=%v", err)
		}
	})

	t.Run("stale-generation status holds flat retirement", func(t *testing.T) {
		// Full replica counts that predate the last spec update do not
		// prove the new pods are up.
		fa := &fakeVolumeAdmin{counts: map[string]int{
			volumeServerNodeAddress(m, 0): 0,
		}}
		r := newEvacTestReconciler(t, fa, m, flatVolumeSTS(m, 1))
		seedReadyTopologySTS(t, ctx, r, m, "dc1")
		sts := &appsv1.StatefulSet{}
		if err := r.Get(ctx, types.NamespacedName{Namespace: "default", Name: "test-volume-dc1"}, sts); err != nil {
			t.Fatalf("get topology StatefulSet: %v", err)
		}
		sts.Status.ObservedGeneration = sts.Generation - 1
		if err := r.Status().Update(ctx, sts); err != nil {
			t.Fatalf("revert observed generation: %v", err)
		}

		done, _, err := r.ensureVolumeServers(ctx, m)
		if err != nil {
			t.Fatalf("ensureVolumeServers: %v", err)
		}
		if !done {
			t.Fatal("expected a hold while status lags the spec generation")
		}
		if err := r.Get(ctx, types.NamespacedName{Namespace: "default", Name: "test-volume"}, &appsv1.StatefulSet{}); err != nil {
			t.Fatalf("flat StatefulSet must be kept while status is stale: %v", err)
		}
	})
}

// spec.volume with replicas runs servers of its own next to the topology
// groups and keeps being reconciled; only replicas: 0 hands volume duty to
// the groups and retires the flat set.
func TestEnsureVolumeServersTopologyKeepsFlatReplicas(t *testing.T) {
	ctx := context.Background()
	withFlat := func(replicas int32) *seaweedv1.Seaweed {
		m := topologyOnlySeaweed()
		m.Spec.Volume = &seaweedv1.VolumeSpec{Replicas: replicas}
		m.Spec.Volume.Requests = corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Gi")}
		return m
	}

	t.Run("flat set is created next to the groups", func(t *testing.T) {
		m := withFlat(2)
		r := newEvacTestReconciler(t, &fakeVolumeAdmin{}, m)

		if _, _, err := r.ensureVolumeServers(ctx, m); err != nil {
			t.Fatalf("ensureVolumeServers: %v", err)
		}
		for _, name := range []string{"test-volume", "test-volume-dc1"} {
			if err := r.Get(ctx, types.NamespacedName{Namespace: "default", Name: name}, &appsv1.StatefulSet{}); err != nil {
				t.Fatalf("StatefulSet %s: %v", name, err)
			}
		}
		for _, svc := range []string{"test-volume-peer", "test-volume-0", "test-volume-1"} {
			if err := r.Get(ctx, types.NamespacedName{Namespace: "default", Name: svc}, &corev1.Service{}); err != nil {
				t.Fatalf("flat service %s: %v", svc, err)
			}
		}
	})

	t.Run("existing flat set follows the spec", func(t *testing.T) {
		m := withFlat(2)
		fa := &fakeVolumeAdmin{counts: map[string]int{
			volumeServerNodeAddress(m, 0): 3,
			volumeServerNodeAddress(m, 1): 3,
		}}
		r := newEvacTestReconciler(t, fa, m)
		old := m.DeepCopy()
		old.Spec.Image = "seaweedfs/seaweedfs:old"
		sts := r.createVolumeServerStatefulSet(old)
		sts.OwnerReferences = []metav1.OwnerReference{controllerRef(m, "StatefulSet")}
		if err := r.Create(ctx, sts); err != nil {
			t.Fatalf("create flat StatefulSet: %v", err)
		}
		seedReadyTopologySTS(t, ctx, r, m, "dc1")

		if _, _, err := r.ensureVolumeServers(ctx, m); err != nil {
			t.Fatalf("ensureVolumeServers: %v", err)
		}
		got := &appsv1.StatefulSet{}
		if err := r.Get(ctx, types.NamespacedName{Namespace: "default", Name: "test-volume"}, got); err != nil {
			t.Fatalf("flat StatefulSet must stay: %v", err)
		}
		if n := ptr.Deref(got.Spec.Replicas, 0); n != 2 {
			t.Fatalf("flat replicas = %d, want 2", n)
		}
		if image := got.Spec.Template.Spec.Containers[0].Image; image != m.Spec.Image {
			t.Fatalf("flat image = %q, want %q", image, m.Spec.Image)
		}
		if nodes := fa.evacuatedNodes(); len(nodes) != 0 {
			t.Fatalf("flat servers evacuated: %v", nodes)
		}
	})

	t.Run("flat DaemonSet switched to a StatefulSet drains first", func(t *testing.T) {
		m := withFlat(2)
		ds, pod := flatDaemonSetWithPod(m, "test-volume-abcde", "10.0.0.5")
		fa := &fakeVolumeAdmin{counts: map[string]int{"10.0.0.5:8444": 6}}
		r := newEvacTestReconciler(t, fa, m, ds, pod)
		seedReadyTopologySTS(t, ctx, r, m, "dc1")

		done, _, err := r.ensureVolumeServers(ctx, m)
		if err != nil {
			t.Fatalf("ensureVolumeServers: %v", err)
		}
		if !done {
			t.Fatal("expected the DaemonSet drain to hold reconciliation")
		}
		if err := r.Get(ctx, types.NamespacedName{Namespace: "default", Name: "test-volume"}, &appsv1.DaemonSet{}); err != nil {
			t.Fatalf("DaemonSet must be kept while its server holds volumes: %v", err)
		}
		waitForEvacuation(t, fa, "10.0.0.5:8444")
	})

	t.Run("replicas 0 retires the flat set", func(t *testing.T) {
		m := withFlat(0)
		fa := &fakeVolumeAdmin{counts: map[string]int{
			volumeServerNodeAddress(m, 0): 0,
			volumeServerNodeAddress(m, 1): 0,
		}}
		r := newEvacTestReconciler(t, fa, m, flatVolumeSTS(m, 2))
		seedReadyTopologySTS(t, ctx, r, m, "dc1")

		if _, _, err := r.ensureVolumeServers(ctx, m); err != nil {
			t.Fatalf("ensureVolumeServers: %v", err)
		}
		if err := r.Get(ctx, types.NamespacedName{Namespace: "default", Name: "test-volume"}, &appsv1.StatefulSet{}); !apierrors.IsNotFound(err) {
			t.Fatalf("drained flat StatefulSet should be deleted, got err=%v", err)
		}
	})
}

// Per-replica Services outlive scale-ins because nothing pruned them; with
// ingress hosts following live Services that meant dead routes. Pruning keys
// off the workload's live replica count so a replica held for evacuation
// keeps its Service until its pod is gone.
func TestPruneStaleVolumeServices(t *testing.T) {
	ctx := context.Background()

	t.Run("topology scale-in prunes the dropped ordinal's service", func(t *testing.T) {
		m := topologyOnlySeaweed()
		// Live group is at 1 replica; a service for the already-removed
		// ordinal 1 is left over from before the scale-in.
		r := newEvacTestReconciler(t, &fakeVolumeAdmin{}, m)
		seedReadyTopologySTS(t, ctx, r, m, "dc1")
		for _, svc := range []*corev1.Service{
			flatVolumeService("test-volume-dc1-0", "default", m.UID),
			flatVolumeService("test-volume-dc1-1", "default", m.UID),
		} {
			svc.Labels["seaweedfs/topology"] = "dc1"
			if err := r.Create(ctx, svc); err != nil {
				t.Fatalf("create service %s: %v", svc.Name, err)
			}
		}

		if _, _, err := r.pruneStaleVolumeServices(ctx, m); err != nil {
			t.Fatalf("pruneStaleVolumeServices: %v", err)
		}
		if err := r.Get(ctx, types.NamespacedName{Namespace: "default", Name: "test-volume-dc1-0"}, &corev1.Service{}); err != nil {
			t.Fatalf("live ordinal's service must stay: %v", err)
		}
		if err := r.Get(ctx, types.NamespacedName{Namespace: "default", Name: "test-volume-dc1-1"}, &corev1.Service{}); !apierrors.IsNotFound(err) {
			t.Fatalf("stale ordinal's service should be pruned, got err=%v", err)
		}
	})

	t.Run("flat scale-in prunes only beyond the live replica count", func(t *testing.T) {
		m := topologyOnlySeaweed()
		m.Spec.Volume = &seaweedv1.VolumeSpec{Replicas: 1}
		m.Spec.VolumeTopology = nil
		r := newEvacTestReconciler(t, &fakeVolumeAdmin{}, m)
		// Seed the workload from the desired object — a hand-rolled fixture
		// without the claim templates would be deleted for recreation
		// before pruning runs.
		sts := r.createVolumeServerStatefulSet(m)
		sts.OwnerReferences = []metav1.OwnerReference{controllerRef(m, "StatefulSet")}
		if err := r.Create(ctx, sts); err != nil {
			t.Fatalf("create flat StatefulSet: %v", err)
		}
		for _, name := range []string{"test-volume-0", "test-volume-1", "test-volume-peer"} {
			if err := r.Create(ctx, flatVolumeService(name, "default", m.UID)); err != nil {
				t.Fatalf("create service %s: %v", name, err)
			}
		}

		if _, _, err := r.ensureVolumeServers(ctx, m); err != nil {
			t.Fatalf("ensureVolumeServers: %v", err)
		}
		if err := r.Get(ctx, types.NamespacedName{Namespace: "default", Name: "test-volume-0"}, &corev1.Service{}); err != nil {
			t.Fatalf("live ordinal's service must stay: %v", err)
		}
		if err := r.Get(ctx, types.NamespacedName{Namespace: "default", Name: "test-volume-1"}, &corev1.Service{}); !apierrors.IsNotFound(err) {
			t.Fatalf("stale ordinal's service should be pruned, got err=%v", err)
		}
		if err := r.Get(ctx, types.NamespacedName{Namespace: "default", Name: "test-volume-peer"}, &corev1.Service{}); err != nil {
			t.Fatalf("peer service is not per-replica and must stay: %v", err)
		}
	})

	t.Run("evacuation-held ordinals keep their services", func(t *testing.T) {
		m := topologyOnlySeaweed()
		m.Spec.Volume = &seaweedv1.VolumeSpec{Replicas: 1}
		m.Spec.VolumeTopology = nil
		// Mid-drain: desired 1, but the populated ordinal 1 holds the set
		// at 2 — its pod still serves on test-volume-1.
		fa := &fakeVolumeAdmin{counts: map[string]int{
			volumeServerNodeAddress(m, 0): 0,
			volumeServerNodeAddress(m, 1): 5,
		}}
		r := newEvacTestReconciler(t, fa, m)
		sts := r.createVolumeServerStatefulSet(m)
		sts.Spec.Replicas = ptr.To(int32(2))
		sts.OwnerReferences = []metav1.OwnerReference{controllerRef(m, "StatefulSet")}
		if err := r.Create(ctx, sts); err != nil {
			t.Fatalf("create flat StatefulSet: %v", err)
		}
		for _, name := range []string{"test-volume-0", "test-volume-1"} {
			if err := r.Create(ctx, flatVolumeService(name, "default", m.UID)); err != nil {
				t.Fatalf("create service %s: %v", name, err)
			}
		}

		if _, _, err := r.ensureVolumeServers(ctx, m); err != nil {
			t.Fatalf("ensureVolumeServers: %v", err)
		}
		if err := r.Get(ctx, types.NamespacedName{Namespace: "default", Name: "test-volume-1"}, &corev1.Service{}); err != nil {
			t.Fatalf("evacuation-held ordinal's service must stay: %v", err)
		}
		waitForEvacuation(t, fa, volumeServerNodeAddress(m, 1))
	})
}

// The HostSuffix all-in-one Ingress publishes a host per live per-replica
// volume Service — the same name the pod advertises as -publicUrl — for flat
// and topology servers alike. A replica held during evacuation keeps its
// host; a pruned Service's host disappears.
func TestCreateAllIngressVolumeHosts(t *testing.T) {
	ctx := context.Background()
	suffix := "example.com"

	t.Run("topology-only CR publishes topology replica hosts", func(t *testing.T) {
		m := topologyOnlySeaweed()
		m.Spec.HostSuffix = &suffix
		topoSvc := flatVolumeService("test-volume-dc1-0", "default", m.UID)
		topoSvc.Labels["seaweedfs/topology"] = "dc1"
		r, _ := componentIngressTestReconciler(t, m, topoSvc)

		ing, err := r.createAllIngress(ctx, m)
		if err != nil {
			t.Fatalf("createAllIngress: %v", err)
		}
		var hosts []string
		for _, rule := range ing.Spec.Rules {
			hosts = append(hosts, rule.Host)
		}
		sort.Strings(hosts)
		want := []string{"filer.example.com", "test-volume-dc1-0.example.com"}
		if len(hosts) != len(want) || hosts[0] != want[0] || hosts[1] != want[1] {
			t.Fatalf("hosts = %v, want %v", hosts, want)
		}
	})

	t.Run("flat services still serving keep their hosts", func(t *testing.T) {
		m := topologyOnlySeaweed()
		m.Spec.HostSuffix = &suffix
		// Mid-migration: flat services still exist alongside topology ones.
		topoSvc := flatVolumeService("test-volume-dc1-0", "default", m.UID)
		topoSvc.Labels["seaweedfs/topology"] = "dc1"
		r, _ := componentIngressTestReconciler(t, m,
			topoSvc,
			flatVolumeService("test-volume-0", "default", m.UID),
			flatVolumeService("test-volume-peer", "default", m.UID),
		)

		ing, err := r.createAllIngress(ctx, m)
		if err != nil {
			t.Fatalf("createAllIngress: %v", err)
		}
		var hosts []string
		for _, rule := range ing.Spec.Rules {
			hosts = append(hosts, rule.Host)
		}
		sort.Strings(hosts)
		// test-volume-peer is not a per-replica Service and gets no host.
		want := []string{
			"filer.example.com",
			"test-volume-0.example.com",
			"test-volume-dc1-0.example.com",
		}
		if len(hosts) != len(want) {
			t.Fatalf("hosts = %v, want %v", hosts, want)
		}
		for i := range want {
			if hosts[i] != want[i] {
				t.Fatalf("hosts = %v, want %v", hosts, want)
			}
		}
	})

	t.Run("pruned flat services lose their hosts", func(t *testing.T) {
		m := topologyOnlySeaweed()
		m.Spec.HostSuffix = &suffix
		m.Spec.Volume = &seaweedv1.VolumeSpec{Replicas: 0} // defaults only
		topoSvc := flatVolumeService("test-volume-dc1-0", "default", m.UID)
		topoSvc.Labels["seaweedfs/topology"] = "dc1"
		r, _ := componentIngressTestReconciler(t, m, topoSvc)

		ing, err := r.createAllIngress(ctx, m)
		if err != nil {
			t.Fatalf("createAllIngress: %v", err)
		}
		for _, rule := range ing.Spec.Rules {
			if rule.Host == "test-volume-0.example.com" || rule.Host == "test-volume-1.example.com" {
				t.Fatalf("dead flat host %s still published after services pruned", rule.Host)
			}
		}
	})
}

// While a flat workload is mid-drain it is still running, so status must
// count its live replicas — but never the removed spec.volume.replicas, and
// never a foreign object that happens to share the generated name.
func TestGetVolumeStatusCountsDrainingFlatWorkload(t *testing.T) {
	m := topologyOnlySeaweed()
	// spec.volume is still set here, as in a mid-migration CR whose storage
	// requests are inherited by the topology groups.
	m.Spec.Volume = &seaweedv1.VolumeSpec{Replicas: 0}

	t.Run("owned flat set reports live replicas", func(t *testing.T) {
		sts := flatVolumeSTS(m, 2)
		sts.Status.ReadyReplicas = 1
		r := newEvacTestReconciler(t, &fakeVolumeAdmin{}, m, sts)

		status, err := r.getVolumeStatus(context.Background(), m)
		if err != nil {
			t.Fatalf("getVolumeStatus: %v", err)
		}
		// Flat contributes its live 2/1, topology its desired 1/0.
		if status.Replicas != 3 || status.ReadyReplicas != 1 {
			t.Fatalf("status = %d/%d, want 3/1 (2 live flat + 1 topology)", status.ReadyReplicas, status.Replicas)
		}
	})

	t.Run("unowned flat set is ignored", func(t *testing.T) {
		sts := flatVolumeSTS(m, 2)
		sts.Status.ReadyReplicas = 1
		sts.OwnerReferences = nil
		r := newEvacTestReconciler(t, &fakeVolumeAdmin{}, m, sts)

		status, err := r.getVolumeStatus(context.Background(), m)
		if err != nil {
			t.Fatalf("getVolumeStatus: %v", err)
		}
		if status.Replicas != 1 || status.ReadyReplicas != 0 {
			t.Fatalf("status = %d/%d, want 1/0 (topology only)", status.ReadyReplicas, status.Replicas)
		}
	})

	t.Run("flat servers held for evacuation do not hide an unready group", func(t *testing.T) {
		m := m.DeepCopy()
		m.Spec.Volume.Replicas = 1
		sts := flatVolumeSTS(m, 2)
		sts.Status.ReadyReplicas = 2
		r := newEvacTestReconciler(t, &fakeVolumeAdmin{}, m, sts)

		status, err := r.getVolumeStatus(context.Background(), m)
		if err != nil {
			t.Fatalf("getVolumeStatus: %v", err)
		}
		if status.Replicas != 2 || status.ReadyReplicas != 1 {
			t.Fatalf("status = %d/%d, want 1/2 (1 of 1 flat + 0 of 1 topology)", status.ReadyReplicas, status.Replicas)
		}
	})

	t.Run("flat replicas next to the groups count from the spec", func(t *testing.T) {
		m := m.DeepCopy()
		m.Spec.Volume.Replicas = 3
		sts := flatVolumeSTS(m, 2)
		sts.Status.ReadyReplicas = 2
		r := newEvacTestReconciler(t, &fakeVolumeAdmin{}, m, sts)

		status, err := r.getVolumeStatus(context.Background(), m)
		if err != nil {
			t.Fatalf("getVolumeStatus: %v", err)
		}
		if status.Replicas != 4 || status.ReadyReplicas != 2 {
			t.Fatalf("status = %d/%d, want 2/4 (3 flat + 1 topology)", status.ReadyReplicas, status.Replicas)
		}
	})
}
