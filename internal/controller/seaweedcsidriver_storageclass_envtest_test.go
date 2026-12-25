package controller

import (
	"context"
	"testing"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"

	seaweedv1 "github.com/seaweedfs/seaweedfs-operator/api/v1"
)

func TestReconcileStorageClassImmutableFields(t *testing.T) {
	_, cli := mustEnvtest(t)
	ctx := context.Background()
	ns := newTestNamespace(t, ctx, cli, "csi-sc")
	r := &SeaweedCSIDriverReconciler{Client: cli, Scheme: cli.Scheme(), Recorder: record.NewFakeRecorder(100), Log: logr.Discard()}

	d := reconcileTestDriver("sc", ns)
	d.Spec.DriverName = ns + ".csi"
	d.Spec.StorageClass = &seaweedv1.CSIStorageClassSpec{Parameters: map[string]string{"replication": "000"}}
	require.NoError(t, cli.Create(ctx, d))
	reconcileN(t, r, ns, "sc", 2)

	key := types.NamespacedName{Name: d.Spec.DriverName}
	sc := &storagev1.StorageClass{}
	require.NoError(t, cli.Get(ctx, key, sc))
	sc.Annotations = map[string]string{"team": "storage"}
	require.NoError(t, cli.Update(ctx, sc))

	require.NoError(t, cli.Get(ctx, types.NamespacedName{Namespace: ns, Name: "sc"}, d))
	retain := corev1.PersistentVolumeReclaimRetain
	d.Spec.StorageClass.Parameters["replication"] = "001"
	d.Spec.StorageClass.ReclaimPolicy = &retain
	require.NoError(t, cli.Update(ctx, d))
	reconcileN(t, r, ns, "sc", 1)

	require.NoError(t, cli.Get(ctx, key, sc))
	assert.Equal(t, "001", sc.Parameters["replication"])
	assert.Equal(t, retain, *sc.ReclaimPolicy)
	assert.Equal(t, "storage", sc.Annotations["team"])
	assert.Equal(t, csiInstanceLabels(d), sc.Labels)
	require.NoError(t, cli.Get(ctx, types.NamespacedName{Namespace: ns, Name: "sc"}, d))
	assert.NotEqual(t, seaweedv1.CSIDriverPhaseFailed, d.Status.Phase)

	// Settings that no StorageClass can have leave the class in use alone.
	recreated := sc.UID
	d.Spec.StorageClass.Parameters[""] = "x"
	require.NoError(t, cli.Update(ctx, d))
	reconcileN(t, r, ns, "sc", 1)
	require.NoError(t, cli.Get(ctx, key, sc))
	assert.Equal(t, recreated, sc.UID)
	require.NoError(t, cli.Get(ctx, types.NamespacedName{Namespace: ns, Name: "sc"}, d))
	assert.Equal(t, seaweedv1.CSIDriverPhaseFailed, d.Status.Phase)
	delete(d.Spec.StorageClass.Parameters, "")

	// A class of the same name that this object did not create is left alone.
	foreign := &storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: ns + "-foreign"}, Provisioner: d.Spec.DriverName}
	require.NoError(t, cli.Create(ctx, foreign))
	d.Spec.StorageClass.Name = foreign.Name
	require.NoError(t, cli.Update(ctx, d))
	reconcileN(t, r, ns, "sc", 1)
	require.NoError(t, cli.Get(ctx, types.NamespacedName{Name: foreign.Name}, sc))
	assert.Equal(t, foreign.UID, sc.UID)
}
