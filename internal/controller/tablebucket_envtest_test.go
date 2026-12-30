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
	"testing"

	seaweedv1 "github.com/seaweedfs/seaweedfs-operator/api/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestTableBucketAdmission(t *testing.T) {
	_, cli := mustEnvtest(t)
	ctx := t.Context()
	ns := newTestNamespace(t, ctx, cli, "table-bucket")

	valid := &seaweedv1.TableBucket{
		ObjectMeta: metav1.ObjectMeta{Name: "analytics", Namespace: ns},
		Spec: seaweedv1.TableBucketSpec{
			SeaweedRef: seaweedv1.SeaweedReference{Name: "lake"},
		},
	}
	if err := cli.Create(ctx, valid); err != nil {
		t.Fatal(err)
	}
	if valid.Spec.ReclaimPolicy != seaweedv1.TableBucketReclaimRetain {
		t.Fatalf("default reclaim = %q", valid.Spec.ReclaimPolicy)
	}

	valid.Spec.SeaweedRef.Name = "other"
	if err := cli.Update(ctx, valid); !apierrors.IsInvalid(err) {
		t.Fatalf("seaweedRef mutation accepted: %v", err)
	}

	bad := &seaweedv1.TableBucket{
		ObjectMeta: metav1.ObjectMeta{Name: "Bad_Name", Namespace: ns},
		Spec: seaweedv1.TableBucketSpec{
			SeaweedRef: seaweedv1.SeaweedReference{Name: "lake"},
		},
	}
	if err := cli.Create(ctx, bad); !apierrors.IsInvalid(err) {
		t.Fatalf("invalid metadata.name accepted: %v", err)
	}

	reserved := &seaweedv1.TableBucket{
		ObjectMeta: metav1.ObjectMeta{Name: "aws-analytics", Namespace: ns},
		Spec: seaweedv1.TableBucketSpec{
			SeaweedRef: seaweedv1.SeaweedReference{Name: "lake"},
		},
	}
	if err := cli.Create(ctx, reserved); !apierrors.IsInvalid(err) {
		t.Fatalf("reserved metadata.name accepted: %v", err)
	}

	named := &seaweedv1.TableBucket{
		ObjectMeta: metav1.ObjectMeta{Name: "analytics-named", Namespace: ns},
		Spec: seaweedv1.TableBucketSpec{
			SeaweedRef: seaweedv1.SeaweedReference{Name: "lake"},
			Name:       "warehouse",
		},
	}
	if err := cli.Create(ctx, named); err != nil {
		t.Fatal(err)
	}
	named.Spec.Name = ""
	if err := cli.Update(ctx, named); !apierrors.IsInvalid(err) {
		t.Fatalf("removing spec.name accepted: %v", err)
	}
}
