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
	"errors"
	"fmt"
	"io"

	"github.com/go-logr/logr"
	"google.golang.org/grpc"

	"github.com/seaweedfs/seaweedfs-operator/internal/controller/swadmin"
	"github.com/seaweedfs/seaweedfs/weed/s3api/s3tables"
)

// TableBucketOwnerUIDTag is stored on a table bucket at create time so a
// later reconcile can recognize a bucket this CR created even if the
// following status write never landed.
const TableBucketOwnerUIDTag = "seaweedfs.com/tablebucket-uid"

// TableBucketAdmin is the surface the TableBucket reconciler uses to drive
// S3 Tables on a Seaweed cluster. Tests inject a fake.
type TableBucketAdmin interface {
	GetTableBucket(ctx context.Context, name string) (*s3tables.GetTableBucketResponse, error)
	CreateTableBucket(ctx context.Context, name, ownerUID string) (string, error)
	ListTableBucketTags(ctx context.Context, name string) (map[string]string, error)
	DeleteTableBucket(ctx context.Context, name string) error
}

// TableBucketAdminFactory builds a TableBucketAdmin for a target cluster.
type TableBucketAdminFactory func(masters, filer string, grpcDialOption grpc.DialOption, log logr.Logger) (TableBucketAdmin, error)

var (
	ErrTableBucketNotFound      = errors.New("table bucket not found")
	ErrTableBucketAlreadyExists = errors.New("table bucket already exists")
	ErrTableBucketNotEmpty      = errors.New("table bucket is not empty")
	ErrTableBucketFormat        = errors.New("bucket exists with a different format")
)

type tableBucketExecuteFunc func(ctx context.Context, op string, req, resp interface{}) error

type swadminTableBucketAdmin struct {
	sa      *swadmin.SeaweedAdmin
	log     logr.Logger
	execute tableBucketExecuteFunc
}

// NewSwadminTableBucketAdmin returns a TableBucketAdmin backed by the
// embedded weed shell filer client.
func NewSwadminTableBucketAdmin(masters, filer string, grpcDialOption grpc.DialOption, log logr.Logger) (TableBucketAdmin, error) {
	return &swadminTableBucketAdmin{
		sa:  swadmin.NewSeaweedAdmin(masters, filer, grpcDialOption, io.Discard),
		log: log,
	}, nil
}

func (a *swadminTableBucketAdmin) Close() error {
	return a.sa.Close()
}

func tableBucketARN(name string) (string, error) {
	return s3tables.BuildBucketARN("", s3tables.DefaultAccountID, name)
}

func (a *swadminTableBucketAdmin) run(ctx context.Context, op string, req, resp interface{}) error {
	if a.execute != nil {
		return a.execute(ctx, op, req, resp)
	}
	return a.sa.ExecuteS3TablesOperation(ctx, op, req, resp)
}

func isS3TablesCode(err error, code string) bool {
	var e *s3tables.S3TablesError
	return errors.As(err, &e) && e.Type == code
}

func (a *swadminTableBucketAdmin) GetTableBucket(ctx context.Context, name string) (*s3tables.GetTableBucketResponse, error) {
	arn, err := tableBucketARN(name)
	if err != nil {
		return nil, err
	}
	var resp s3tables.GetTableBucketResponse
	err = a.run(ctx, "GetTableBucket", &s3tables.GetTableBucketRequest{TableBucketARN: arn}, &resp)
	if err == nil {
		if resp.Format != "" && resp.Format != s3tables.FormatIceberg {
			return nil, fmt.Errorf("%w: %s", ErrTableBucketFormat, resp.Format)
		}
		return &resp, nil
	}
	if isS3TablesCode(err, s3tables.ErrCodeNoSuchBucket) || isS3TablesCode(err, s3tables.ErrCodeNotFoundException) {
		return nil, ErrTableBucketNotFound
	}
	return nil, err
}

func (a *swadminTableBucketAdmin) CreateTableBucket(ctx context.Context, name, ownerUID string) (string, error) {
	var resp s3tables.CreateTableBucketResponse
	req := &s3tables.CreateTableBucketRequest{
		Name:   name,
		Format: s3tables.FormatIceberg,
	}
	if ownerUID != "" {
		req.Tags = map[string]string{TableBucketOwnerUIDTag: ownerUID}
	}
	err := a.run(ctx, "CreateTableBucket", req, &resp)
	if err == nil {
		return resp.ARN, nil
	}
	if isS3TablesCode(err, s3tables.ErrCodeBucketAlreadyExists) || isS3TablesCode(err, s3tables.ErrCodeConflict) {
		got, getErr := a.GetTableBucket(ctx, name)
		if getErr == nil && got != nil {
			return "", ErrTableBucketAlreadyExists
		}
		if errors.Is(getErr, ErrTableBucketFormat) {
			return "", getErr
		}
		return "", ErrTableBucketAlreadyExists
	}
	return "", err
}

func (a *swadminTableBucketAdmin) ListTableBucketTags(ctx context.Context, name string) (map[string]string, error) {
	arn, err := tableBucketARN(name)
	if err != nil {
		return nil, err
	}
	var resp s3tables.ListTagsForResourceResponse
	err = a.run(ctx, "ListTagsForResource", &s3tables.ListTagsForResourceRequest{ResourceARN: arn}, &resp)
	if err == nil {
		if resp.Tags == nil {
			return map[string]string{}, nil
		}
		return resp.Tags, nil
	}
	if isS3TablesCode(err, s3tables.ErrCodeNoSuchBucket) || isS3TablesCode(err, s3tables.ErrCodeNotFoundException) {
		return nil, ErrTableBucketNotFound
	}
	return nil, err
}

func (a *swadminTableBucketAdmin) DeleteTableBucket(ctx context.Context, name string) error {
	arn, err := tableBucketARN(name)
	if err != nil {
		return err
	}
	err = a.run(ctx, "DeleteTableBucket", &s3tables.DeleteTableBucketRequest{TableBucketARN: arn}, nil)
	if err == nil {
		return nil
	}
	if isS3TablesCode(err, s3tables.ErrCodeNoSuchBucket) || isS3TablesCode(err, s3tables.ErrCodeNotFoundException) {
		return ErrTableBucketNotFound
	}
	if isS3TablesCode(err, s3tables.ErrCodeBucketNotEmpty) {
		return ErrTableBucketNotEmpty
	}
	return err
}
