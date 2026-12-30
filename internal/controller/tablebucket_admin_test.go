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

	"github.com/seaweedfs/seaweedfs/weed/s3api/s3_constants"
	"github.com/seaweedfs/seaweedfs/weed/s3api/s3tables"
	"github.com/seaweedfs/seaweedfs/weed/s3api/s3tables/s3tablestest"
)

func TestTableBucketCatalog(t *testing.T) {
	fs := s3tablestest.Start(t)
	client := s3tables.NewManagerClient(fs.Client)
	manager := s3tables.NewManager()
	manager.SetTrusted(true)
	admin := &swadminTableBucketAdmin{execute: func(ctx context.Context, op string, req, resp interface{}) error {
		return manager.Execute(ctx, client, op, req, resp, s3_constants.AccountAdminId)
	}}
	ctx := context.Background()

	if _, err := admin.GetTableBucket(ctx, "missing"); err != ErrTableBucketNotFound {
		t.Fatalf("missing: %v", err)
	}

	arn, err := admin.CreateTableBucket(ctx, "analytics", "uid-analytics")
	if err != nil {
		t.Fatal(err)
	}
	if arn == "" {
		t.Fatal("create returned empty ARN")
	}
	got, err := admin.GetTableBucket(ctx, "analytics")
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "analytics" {
		t.Fatalf("name = %q", got.Name)
	}
	tags, err := admin.ListTableBucketTags(ctx, "analytics")
	if err != nil {
		t.Fatal(err)
	}
	if tags[TableBucketOwnerUIDTag] != "uid-analytics" {
		t.Fatalf("owner tag = %q", tags[TableBucketOwnerUIDTag])
	}
	if _, err := admin.CreateTableBucket(ctx, "analytics", "uid-analytics"); err != ErrTableBucketAlreadyExists {
		t.Fatalf("duplicate create: %v", err)
	}
	if err := admin.DeleteTableBucket(ctx, "analytics"); err != nil {
		t.Fatal(err)
	}
	if err := admin.DeleteTableBucket(ctx, "analytics"); err != ErrTableBucketNotFound {
		t.Fatalf("missing delete: %v", err)
	}
}
