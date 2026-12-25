package controller

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation/field"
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
			reconcileN(t, r, "storage", "sw", 3)

			got := &storagev1.CSIDriver{}
			require.NoError(t, cli.Get(context.Background(), types.NamespacedName{Name: "seaweedfs-csi-driver"}, got))
			require.NotNil(t, got.Spec.FSGroupPolicy)
			assert.Equal(t, storagev1.FileFSGroupPolicy, *got.Spec.FSGroupPolicy)
		})
	}
}
