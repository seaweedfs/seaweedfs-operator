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
	"testing"
	"time"

	"github.com/go-logr/logr"
	"google.golang.org/grpc"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	corev1 "k8s.io/api/core/v1"

	seaweedv1 "github.com/seaweedfs/seaweedfs-operator/api/v1"
	"github.com/seaweedfs/seaweedfs/weed/s3api/s3tables"
)

type fakeTableBucketAdmin struct {
	buckets   map[string]*s3tables.GetTableBucketResponse
	tags      map[string]map[string]string
	createErr error
	deleteErr error
	creates   int
	deletes   []string
}

func (f *fakeTableBucketAdmin) GetTableBucket(_ context.Context, name string) (*s3tables.GetTableBucketResponse, error) {
	if f.buckets == nil {
		return nil, ErrTableBucketNotFound
	}
	got, ok := f.buckets[name]
	if !ok {
		return nil, ErrTableBucketNotFound
	}
	return got, nil
}

func (f *fakeTableBucketAdmin) CreateTableBucket(_ context.Context, name, ownerUID string) (string, error) {
	f.creates++
	if f.createErr != nil {
		return "", f.createErr
	}
	if f.buckets == nil {
		f.buckets = map[string]*s3tables.GetTableBucketResponse{}
	}
	if _, ok := f.buckets[name]; ok {
		return "", ErrTableBucketAlreadyExists
	}
	arn := "arn:aws:s3tables:::bucket/" + name
	f.buckets[name] = &s3tables.GetTableBucketResponse{Name: name, ARN: arn, Format: s3tables.FormatIceberg}
	if ownerUID != "" {
		if f.tags == nil {
			f.tags = map[string]map[string]string{}
		}
		f.tags[name] = map[string]string{TableBucketOwnerUIDTag: ownerUID}
	}
	return arn, nil
}

func (f *fakeTableBucketAdmin) ListTableBucketTags(_ context.Context, name string) (map[string]string, error) {
	if f.buckets == nil {
		return nil, ErrTableBucketNotFound
	}
	if _, ok := f.buckets[name]; !ok {
		return nil, ErrTableBucketNotFound
	}
	if f.tags == nil || f.tags[name] == nil {
		return map[string]string{}, nil
	}
	out := make(map[string]string, len(f.tags[name]))
	for k, v := range f.tags[name] {
		out[k] = v
	}
	return out, nil
}

func (f *fakeTableBucketAdmin) DeleteTableBucket(_ context.Context, name string) error {
	f.deletes = append(f.deletes, name)
	if f.deleteErr != nil {
		return f.deleteErr
	}
	if f.buckets != nil {
		delete(f.buckets, name)
	}
	if f.tags != nil {
		delete(f.tags, name)
	}
	return nil
}

func tableBucketScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := seaweedv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return scheme
}

func icebergSeaweed() *seaweedv1.Seaweed {
	return &seaweedv1.Seaweed{
		ObjectMeta: metav1.ObjectMeta{Name: "lake", Namespace: "seaweedfs"},
		Spec: seaweedv1.SeaweedSpec{
			Master: &seaweedv1.MasterSpec{Replicas: 1},
			Filer: &seaweedv1.FilerSpec{
				Replicas: 1,
				S3:       &seaweedv1.S3Config{Enabled: true},
				Iceberg:  &seaweedv1.IcebergConfig{Enabled: true},
			},
			S3: &seaweedv1.S3GatewaySpec{Replicas: 1},
		},
	}
}

func newTableBucketReconciler(t *testing.T, admin TableBucketAdmin, objs ...client.Object) (*TableBucketReconciler, client.Client) {
	t.Helper()
	scheme := tableBucketScheme(t)
	builder := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&seaweedv1.TableBucket{})
	if len(objs) > 0 {
		builder = builder.WithObjects(objs...)
	}
	cli := builder.Build()
	return &TableBucketReconciler{
		Client: cli,
		Log:    logr.Discard(),
		Scheme: scheme,
		AdminFactory: func(string, string, grpc.DialOption, logr.Logger) (TableBucketAdmin, error) {
			return admin, nil
		},
	}, cli
}

func TestTableBucketCreatesAndPublishesEndpoints(t *testing.T) {
	tb := &seaweedv1.TableBucket{
		ObjectMeta: metav1.ObjectMeta{Name: "analytics", Namespace: "apps", UID: "uid-create", Finalizers: []string{TableBucketFinalizer}},
		Spec: seaweedv1.TableBucketSpec{
			SeaweedRef: seaweedv1.SeaweedReference{Name: "lake", Namespace: "seaweedfs"},
		},
	}
	grant := &seaweedv1.ResourceReferenceGrant{
		ObjectMeta: metav1.ObjectMeta{Name: "allow-apps", Namespace: "seaweedfs"},
		Spec: seaweedv1.ResourceReferenceGrantSpec{
			From: []seaweedv1.ReferenceGrantFrom{{Group: groupSeaweed, Kind: kindTableBucket, Namespace: "apps"}},
			To:   []seaweedv1.ReferenceGrantTo{{Group: groupSeaweed, Kind: kindSeaweed}},
		},
	}
	admin := &fakeTableBucketAdmin{}
	r, cli := newTableBucketReconciler(t, admin, tb, icebergSeaweed(), grant)

	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Namespace: "apps", Name: "analytics"}}); err != nil {
		t.Fatal(err)
	}
	var got seaweedv1.TableBucket
	if err := cli.Get(context.Background(), types.NamespacedName{Namespace: "apps", Name: "analytics"}, &got); err != nil {
		t.Fatal(err)
	}
	if got.Status.Phase != seaweedv1.TableBucketPhaseReady {
		t.Fatalf("phase = %s", got.Status.Phase)
	}
	if got.Status.TableBucketName != "analytics" || got.Status.Warehouse != "analytics" {
		t.Fatalf("status names = %+v", got.Status)
	}
	if got.Status.CatalogEndpoint != "http://lake-filer.seaweedfs.svc:8181" {
		t.Fatalf("catalog = %q", got.Status.CatalogEndpoint)
	}
	if got.Status.S3Endpoint != "http://lake-s3.seaweedfs.svc:8333" {
		t.Fatalf("s3 = %q", got.Status.S3Endpoint)
	}
	if admin.creates != 1 {
		t.Fatalf("creates = %d", admin.creates)
	}
}

func TestTableBucketRefusesForeignBucket(t *testing.T) {
	tb := &seaweedv1.TableBucket{
		ObjectMeta: metav1.ObjectMeta{Name: "analytics", Namespace: "apps", UID: "uid-foreign", Finalizers: []string{TableBucketFinalizer}},
		Spec: seaweedv1.TableBucketSpec{
			SeaweedRef: seaweedv1.SeaweedReference{Name: "lake", Namespace: "apps"},
		},
	}
	sw := icebergSeaweed()
	sw.Namespace = "apps"
	admin := &fakeTableBucketAdmin{buckets: map[string]*s3tables.GetTableBucketResponse{
		"analytics": {Name: "analytics", ARN: "arn:aws:s3tables:::bucket/analytics", Format: s3tables.FormatIceberg},
	}}
	r, cli := newTableBucketReconciler(t, admin, tb, sw)
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Namespace: "apps", Name: "analytics"}}); err != nil {
		t.Fatal(err)
	}
	var got seaweedv1.TableBucket
	if err := cli.Get(context.Background(), types.NamespacedName{Namespace: "apps", Name: "analytics"}, &got); err != nil {
		t.Fatal(err)
	}
	if got.Status.Phase != seaweedv1.TableBucketPhaseFailed {
		t.Fatalf("phase = %s", got.Status.Phase)
	}
	if got.Status.TableBucketName != "" {
		t.Fatalf("adopted foreign bucket: %q", got.Status.TableBucketName)
	}
	if admin.creates != 0 {
		t.Fatalf("created over foreign bucket")
	}
}

func TestTableBucketDeleteDoesNotTouchUnownedBucket(t *testing.T) {
	now := metav1.Now()
	tb := &seaweedv1.TableBucket{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "analytics",
			Namespace:         "other",
			Finalizers:        []string{TableBucketFinalizer},
			DeletionTimestamp: &now,
		},
		Spec: seaweedv1.TableBucketSpec{
			SeaweedRef:    seaweedv1.SeaweedReference{Name: "lake", Namespace: "other"},
			ReclaimPolicy: seaweedv1.TableBucketReclaimDelete,
		},
	}
	sw := icebergSeaweed()
	sw.Namespace = "other"
	admin := &fakeTableBucketAdmin{buckets: map[string]*s3tables.GetTableBucketResponse{
		"analytics": {Name: "analytics", ARN: "arn:aws:s3tables:::bucket/analytics"},
	}}
	r, cli := newTableBucketReconciler(t, admin, tb, sw)
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Namespace: "other", Name: "analytics"}}); err != nil {
		t.Fatal(err)
	}
	if len(admin.deletes) != 0 {
		t.Fatalf("deleted unowned bucket: %v", admin.deletes)
	}
	var got seaweedv1.TableBucket
	err := cli.Get(context.Background(), types.NamespacedName{Namespace: "other", Name: "analytics"}, &got)
	if err == nil && controllerutil.ContainsFinalizer(&got, TableBucketFinalizer) {
		t.Fatal("finalizer still present")
	}
}

func TestTableBucketDeleteOwnedBucket(t *testing.T) {
	now := metav1.Now()
	tb := &seaweedv1.TableBucket{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "analytics",
			Namespace:         "apps",
			UID:               "uid-delete",
			Finalizers:        []string{TableBucketFinalizer},
			DeletionTimestamp: &now,
		},
		Spec: seaweedv1.TableBucketSpec{
			SeaweedRef:    seaweedv1.SeaweedReference{Name: "lake", Namespace: "apps"},
			ReclaimPolicy: seaweedv1.TableBucketReclaimDelete,
		},
		Status: seaweedv1.TableBucketStatus{TableBucketName: "analytics"},
	}
	sw := icebergSeaweed()
	sw.Namespace = "apps"
	admin := &fakeTableBucketAdmin{
		buckets: map[string]*s3tables.GetTableBucketResponse{
			"analytics": {Name: "analytics", ARN: "arn:aws:s3tables:::bucket/analytics"},
		},
		tags: map[string]map[string]string{
			"analytics": {TableBucketOwnerUIDTag: "uid-delete"},
		},
	}
	r, _ := newTableBucketReconciler(t, admin, tb, sw)
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Namespace: "apps", Name: "analytics"}}); err != nil {
		t.Fatal(err)
	}
	if len(admin.deletes) != 1 || admin.deletes[0] != "analytics" {
		t.Fatalf("deletes = %v", admin.deletes)
	}
}

func TestTableBucketNameClaimConflict(t *testing.T) {
	older := metav1.NewTime(time.Now().Add(-time.Hour))
	owner := &seaweedv1.TableBucket{
		ObjectMeta: metav1.ObjectMeta{Name: "analytics", Namespace: "team-a", CreationTimestamp: older},
		Spec:       seaweedv1.TableBucketSpec{SeaweedRef: seaweedv1.SeaweedReference{Name: "lake", Namespace: "seaweedfs"}},
	}
	challenger := &seaweedv1.TableBucket{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "analytics",
			Namespace:         "team-b",
			CreationTimestamp: metav1.Now(),
			Finalizers:        []string{TableBucketFinalizer},
		},
		Spec: seaweedv1.TableBucketSpec{SeaweedRef: seaweedv1.SeaweedReference{Name: "lake", Namespace: "seaweedfs"}},
	}
	grant := &seaweedv1.ResourceReferenceGrant{
		ObjectMeta: metav1.ObjectMeta{Name: "allow", Namespace: "seaweedfs"},
		Spec: seaweedv1.ResourceReferenceGrantSpec{
			From: []seaweedv1.ReferenceGrantFrom{
				{Group: groupSeaweed, Kind: kindTableBucket, Namespace: "team-a"},
				{Group: groupSeaweed, Kind: kindTableBucket, Namespace: "team-b"},
			},
			To: []seaweedv1.ReferenceGrantTo{{Group: groupSeaweed, Kind: kindSeaweed}},
		},
	}
	admin := &fakeTableBucketAdmin{}
	r, cli := newTableBucketReconciler(t, admin, owner, challenger, icebergSeaweed(), grant)
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Namespace: "team-b", Name: "analytics"}}); err != nil {
		t.Fatal(err)
	}
	var got seaweedv1.TableBucket
	if err := cli.Get(context.Background(), types.NamespacedName{Namespace: "team-b", Name: "analytics"}, &got); err != nil {
		t.Fatal(err)
	}
	if got.Status.Phase != seaweedv1.TableBucketPhaseFailed {
		t.Fatalf("phase = %s", got.Status.Phase)
	}
	if admin.creates != 0 {
		t.Fatal("challenger created the bucket")
	}
}

func TestTableBucketClientEndpoints(t *testing.T) {
	sw := icebergSeaweed()
	catalog, s3, ok := tableBucketClientEndpoints(sw)
	if !ok {
		t.Fatal("expected catalog")
	}
	if catalog != "http://lake-filer.seaweedfs.svc:8181" {
		t.Fatalf("catalog = %q", catalog)
	}
	if s3 != "http://lake-s3.seaweedfs.svc:8333" {
		t.Fatalf("s3 = %q", s3)
	}

	httpsPort := int32(8334)
	sw.Spec.S3.HTTPSPort = &httpsPort
	sw.Spec.S3.HTTPSOnly = true
	sw.Spec.S3.TLSSecret = &corev1.LocalObjectReference{Name: "s3-tls"}
	_, s3, _ = tableBucketClientEndpoints(sw)
	if s3 != "https://lake-s3.seaweedfs.svc:8334" {
		t.Fatalf("httpsOnly s3 = %q", s3)
	}
}

func TestTableBucketRecoversOwnCreateAfterLostStatus(t *testing.T) {
	tb := &seaweedv1.TableBucket{
		ObjectMeta: metav1.ObjectMeta{Name: "analytics", Namespace: "apps", UID: "uid-recover", Finalizers: []string{TableBucketFinalizer}},
		Spec: seaweedv1.TableBucketSpec{
			SeaweedRef: seaweedv1.SeaweedReference{Name: "lake", Namespace: "apps"},
		},
	}
	sw := icebergSeaweed()
	sw.Namespace = "apps"
	admin := &fakeTableBucketAdmin{
		buckets: map[string]*s3tables.GetTableBucketResponse{
			"analytics": {Name: "analytics", ARN: "arn:aws:s3tables:::bucket/analytics", Format: s3tables.FormatIceberg},
		},
		tags: map[string]map[string]string{
			"analytics": {TableBucketOwnerUIDTag: "uid-recover"},
		},
	}
	r, cli := newTableBucketReconciler(t, admin, tb, sw)
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Namespace: "apps", Name: "analytics"}}); err != nil {
		t.Fatal(err)
	}
	var got seaweedv1.TableBucket
	if err := cli.Get(context.Background(), types.NamespacedName{Namespace: "apps", Name: "analytics"}, &got); err != nil {
		t.Fatal(err)
	}
	if got.Status.Phase != seaweedv1.TableBucketPhaseReady {
		t.Fatalf("phase = %s", got.Status.Phase)
	}
	if got.Status.TableBucketName != "analytics" {
		t.Fatalf("did not recover ownership: %q", got.Status.TableBucketName)
	}
	if admin.creates != 0 {
		t.Fatalf("recreated owned bucket")
	}
}

func TestTableBucketForbiddenPeerDoesNotClaimName(t *testing.T) {
	older := metav1.NewTime(time.Now().Add(-time.Hour))
	squatter := &seaweedv1.TableBucket{
		ObjectMeta: metav1.ObjectMeta{Name: "analytics", Namespace: "team-a", CreationTimestamp: older},
		Spec:       seaweedv1.TableBucketSpec{SeaweedRef: seaweedv1.SeaweedReference{Name: "lake", Namespace: "seaweedfs"}},
	}
	challenger := &seaweedv1.TableBucket{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "analytics",
			Namespace:         "team-b",
			UID:               "uid-challenger",
			CreationTimestamp: metav1.Now(),
			Finalizers:        []string{TableBucketFinalizer},
		},
		Spec: seaweedv1.TableBucketSpec{SeaweedRef: seaweedv1.SeaweedReference{Name: "lake", Namespace: "seaweedfs"}},
	}
	grant := &seaweedv1.ResourceReferenceGrant{
		ObjectMeta: metav1.ObjectMeta{Name: "allow-b", Namespace: "seaweedfs"},
		Spec: seaweedv1.ResourceReferenceGrantSpec{
			From: []seaweedv1.ReferenceGrantFrom{
				{Group: groupSeaweed, Kind: kindTableBucket, Namespace: "team-b"},
			},
			To: []seaweedv1.ReferenceGrantTo{{Group: groupSeaweed, Kind: kindSeaweed}},
		},
	}
	admin := &fakeTableBucketAdmin{}
	r, cli := newTableBucketReconciler(t, admin, squatter, challenger, icebergSeaweed(), grant)
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Namespace: "team-b", Name: "analytics"}}); err != nil {
		t.Fatal(err)
	}
	var got seaweedv1.TableBucket
	if err := cli.Get(context.Background(), types.NamespacedName{Namespace: "team-b", Name: "analytics"}, &got); err != nil {
		t.Fatal(err)
	}
	if got.Status.Phase != seaweedv1.TableBucketPhaseReady {
		t.Fatalf("phase = %s", got.Status.Phase)
	}
	if admin.creates != 1 {
		t.Fatalf("creates = %d", admin.creates)
	}
}

func TestTableBucketRetainDeleteSkipsClusterCredentials(t *testing.T) {
	now := metav1.Now()
	tb := &seaweedv1.TableBucket{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "analytics",
			Namespace:         "apps",
			Finalizers:        []string{TableBucketFinalizer},
			DeletionTimestamp: &now,
		},
		Spec: seaweedv1.TableBucketSpec{
			SeaweedRef:    seaweedv1.SeaweedReference{Name: "lake", Namespace: "apps"},
			ReclaimPolicy: seaweedv1.TableBucketReclaimRetain,
		},
		Status: seaweedv1.TableBucketStatus{TableBucketName: "analytics"},
	}
	sw := icebergSeaweed()
	sw.Namespace = "apps"
	r, cli := newTableBucketReconciler(t, &fakeTableBucketAdmin{}, tb, sw)
	r.AdminFactory = func(string, string, grpc.DialOption, logr.Logger) (TableBucketAdmin, error) {
		t.Fatal("Retain deletion must not load cluster credentials")
		return nil, nil
	}
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Namespace: "apps", Name: "analytics"}}); err != nil {
		t.Fatal(err)
	}
	var got seaweedv1.TableBucket
	err := cli.Get(context.Background(), types.NamespacedName{Namespace: "apps", Name: "analytics"}, &got)
	if err == nil && controllerutil.ContainsFinalizer(&got, TableBucketFinalizer) {
		t.Fatal("finalizer still present")
	}
}

func TestTableBucketCatalogPendingWithoutFilerS3(t *testing.T) {
	tb := &seaweedv1.TableBucket{
		ObjectMeta: metav1.ObjectMeta{Name: "analytics", Namespace: "apps", UID: "uid-nos3", Finalizers: []string{TableBucketFinalizer}},
		Spec: seaweedv1.TableBucketSpec{
			SeaweedRef: seaweedv1.SeaweedReference{Name: "lake", Namespace: "apps"},
		},
	}
	sw := icebergSeaweed()
	sw.Namespace = "apps"
	sw.Spec.Filer.S3 = nil
	admin := &fakeTableBucketAdmin{}
	r, cli := newTableBucketReconciler(t, admin, tb, sw)
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Namespace: "apps", Name: "analytics"}}); err != nil {
		t.Fatal(err)
	}
	var got seaweedv1.TableBucket
	if err := cli.Get(context.Background(), types.NamespacedName{Namespace: "apps", Name: "analytics"}, &got); err != nil {
		t.Fatal(err)
	}
	if got.Status.Phase != seaweedv1.TableBucketPhasePending {
		t.Fatalf("phase = %s", got.Status.Phase)
	}
	if got.Status.CatalogEndpoint != "" {
		t.Fatalf("catalog = %q", got.Status.CatalogEndpoint)
	}
}

func TestTableBucketRefusesReplacementBucket(t *testing.T) {
	tb := &seaweedv1.TableBucket{
		ObjectMeta: metav1.ObjectMeta{Name: "analytics", Namespace: "apps", UID: "uid-original", Finalizers: []string{TableBucketFinalizer}},
		Spec: seaweedv1.TableBucketSpec{
			SeaweedRef: seaweedv1.SeaweedReference{Name: "lake", Namespace: "apps"},
		},
		Status: seaweedv1.TableBucketStatus{TableBucketName: "analytics"},
	}
	sw := icebergSeaweed()
	sw.Namespace = "apps"
	admin := &fakeTableBucketAdmin{
		buckets: map[string]*s3tables.GetTableBucketResponse{
			"analytics": {Name: "analytics", ARN: "arn:aws:s3tables:::bucket/analytics", Format: s3tables.FormatIceberg},
		},
		tags: map[string]map[string]string{
			"analytics": {TableBucketOwnerUIDTag: "uid-replacement"},
		},
	}
	r, cli := newTableBucketReconciler(t, admin, tb, sw)
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Namespace: "apps", Name: "analytics"}}); err != nil {
		t.Fatal(err)
	}
	var got seaweedv1.TableBucket
	if err := cli.Get(context.Background(), types.NamespacedName{Namespace: "apps", Name: "analytics"}, &got); err != nil {
		t.Fatal(err)
	}
	if got.Status.Phase != seaweedv1.TableBucketPhaseFailed {
		t.Fatalf("phase = %s", got.Status.Phase)
	}
}

func TestTableBucketConflictHolders(t *testing.T) {
	newTB := func(ns string, age time.Duration, recorded string) *seaweedv1.TableBucket {
		return &seaweedv1.TableBucket{
			ObjectMeta: metav1.ObjectMeta{
				Name: "analytics", Namespace: ns, Finalizers: []string{TableBucketFinalizer},
				CreationTimestamp: metav1.NewTime(time.Now().Add(-age)),
			},
			Spec:   seaweedv1.TableBucketSpec{SeaweedRef: seaweedv1.SeaweedReference{Name: "lake", Namespace: "seaweedfs"}},
			Status: seaweedv1.TableBucketStatus{TableBucketName: recorded},
		}
	}
	grant := &seaweedv1.ResourceReferenceGrant{
		ObjectMeta: metav1.ObjectMeta{Name: "allow", Namespace: "seaweedfs"},
		Spec: seaweedv1.ResourceReferenceGrantSpec{
			From: []seaweedv1.ReferenceGrantFrom{{Group: groupSeaweed, Kind: kindTableBucket, Namespace: "granted"}},
			To:   []seaweedv1.ReferenceGrantTo{{Group: groupSeaweed, Kind: kindSeaweed}},
		},
	}
	now := metav1.Now()
	deleting := newTB("granted", 0, "analytics")
	deleting.DeletionTimestamp = &now
	deletingUnrecorded := newTB("granted", time.Hour, "")
	deletingUnrecorded.DeletionTimestamp = &now

	for _, tc := range []struct {
		name       string
		self, peer *seaweedv1.TableBucket
		conflict   bool
	}{
		{"older permitted claimant wins", newTB("seaweedfs", 0, ""), newTB("granted", time.Hour, ""), true},
		{"older claimant without a grant", newTB("seaweedfs", 0, ""), newTB("denied", time.Hour, ""), false},
		{"holder whose grant was revoked", newTB("seaweedfs", time.Hour, ""), newTB("denied", 0, "analytics"), true},
		{"younger holder", newTB("seaweedfs", time.Hour, ""), newTB("granted", 0, "analytics"), true},
		{"holder is not displaced by an older claimant", newTB("seaweedfs", 0, "analytics"), newTB("granted", time.Hour, ""), false},
		{"holder being deleted", newTB("seaweedfs", time.Hour, ""), deleting, true},
		{"claimant being deleted", newTB("seaweedfs", 0, ""), deletingUnrecorded, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, cli := newTableBucketReconciler(t, nil, tc.self, tc.peer, grant)
			owner, err := tableBucketConflict(t.Context(), cli, tc.self, "analytics")
			if err != nil {
				t.Fatal(err)
			}
			if (owner != nil) != tc.conflict {
				t.Fatalf("conflict = %v, want %v", owner != nil, tc.conflict)
			}
		})
	}
}

func TestTableBucketDeleteWithTheOwnerTag(t *testing.T) {
	now := metav1.Now()
	for _, tc := range []struct {
		name, recorded, tag string
		deletes             int
	}{
		{"create was never recorded", "", "uid-1", 1},
		{"bucket was replaced", "analytics", "uid-2", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tb := &seaweedv1.TableBucket{
				ObjectMeta: metav1.ObjectMeta{
					Name: "analytics", Namespace: "seaweedfs", UID: "uid-1",
					Finalizers: []string{TableBucketFinalizer}, DeletionTimestamp: &now,
				},
				Spec: seaweedv1.TableBucketSpec{
					SeaweedRef:    seaweedv1.SeaweedReference{Name: "lake"},
					ReclaimPolicy: seaweedv1.TableBucketReclaimDelete,
				},
				Status: seaweedv1.TableBucketStatus{TableBucketName: tc.recorded},
			}
			admin := &fakeTableBucketAdmin{}
			if _, err := admin.CreateTableBucket(t.Context(), "analytics", tc.tag); err != nil {
				t.Fatal(err)
			}
			r, cli := newTableBucketReconciler(t, admin, tb, icebergSeaweed())
			key := client.ObjectKeyFromObject(tb)
			if _, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: key}); err != nil {
				t.Fatal(err)
			}
			if len(admin.deletes) != tc.deletes {
				t.Fatalf("deletes = %v, want %d", admin.deletes, tc.deletes)
			}
			if err := cli.Get(t.Context(), key, &seaweedv1.TableBucket{}); !apierrors.IsNotFound(err) {
				t.Fatalf("finalizer not released: %v", err)
			}
		})
	}
}
