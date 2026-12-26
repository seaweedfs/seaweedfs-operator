package controller

import (
	"context"
	"testing"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

// An installed CSIDriver object gets fsGroupPolicy File, also where the
// apiserver refuses to update it in place.
func TestReconcileCSIDriverFSGroupPolicy(t *testing.T) {
	for name, immutable := range map[string]bool{"updated": false, "recreated": true} {
		t.Run(name, func(t *testing.T) {
			old := storagev1.ReadWriteOnceWithFSTypeFSGroupPolicy
			installed := &storagev1.CSIDriver{
				ObjectMeta: metav1.ObjectMeta{Name: "seaweedfs-csi-driver"},
				Spec:       storagev1.CSIDriverSpec{FSGroupPolicy: &old},
			}
			r, cli := newCSIReconciler(t, reconcileTestDriver("sw", "storage"), installed)
			if immutable {
				r.Client = interceptor.NewClient(cli.(client.WithWatch), interceptor.Funcs{
					Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
						if _, ok := obj.(*storagev1.CSIDriver); ok {
							return apierrors.NewInvalid(storagev1.SchemeGroupVersion.WithKind("CSIDriver").GroupKind(), obj.GetName(),
								field.ErrorList{field.Invalid(field.NewPath("spec", "fsGroupPolicy"), nil, "field is immutable")})
						}
						return c.Update(ctx, obj, opts...)
					},
				})
			}
			got := &storagev1.CSIDriver{}
			for range 3 {
				reconcileN(t, r, "storage", "sw", 1)
				// no pass may leave the kubelet without the object
				require.NoError(t, cli.Get(context.Background(), types.NamespacedName{Name: "seaweedfs-csi-driver"}, got))
			}
			require.NotNil(t, got.Spec.FSGroupPolicy)
			assert.Equal(t, storagev1.FileFSGroupPolicy, *got.Spec.FSGroupPolicy)
		})
	}
}

// attachRequired cannot be updated: a real apiserver takes the replacement in
// the same pass.
func TestReconcileCSIDriverAttachRequired(t *testing.T) {
	_, cli := mustEnvtest(t)
	ctx := context.Background()
	ns := newTestNamespace(t, ctx, cli, "csi-driver")
	r := &SeaweedCSIDriverReconciler{Client: cli, Scheme: cli.Scheme(), Recorder: record.NewFakeRecorder(100), Log: logr.Discard()}

	d := reconcileTestDriver("drv", ns)
	d.Spec.DriverName = ns + ".csi"
	require.NoError(t, cli.Create(ctx, d))
	reconcileN(t, r, ns, "drv", 2)
	key := types.NamespacedName{Name: d.Spec.DriverName}
	installed := &storagev1.CSIDriver{}
	require.NoError(t, cli.Get(ctx, key, installed))

	require.NoError(t, cli.Get(ctx, types.NamespacedName{Namespace: ns, Name: "drv"}, d))
	enabled := !attacherEnabled(d)
	d.Spec.Controller.AttacherEnabled = &enabled
	require.NoError(t, cli.Update(ctx, d))
	reconcileN(t, r, ns, "drv", 1)

	got := &storagev1.CSIDriver{}
	require.NoError(t, cli.Get(ctx, key, got))
	assert.Equal(t, enabled, *got.Spec.AttachRequired)
	assert.NotEqual(t, installed.UID, got.UID)
}
