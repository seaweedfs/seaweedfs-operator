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

package swadmin

import (
	"context"

	"github.com/seaweedfs/seaweedfs/weed/pb/filer_pb"
	"github.com/seaweedfs/seaweedfs/weed/s3api/s3_constants"
	"github.com/seaweedfs/seaweedfs/weed/s3api/s3tables"
)

// ExecuteS3TablesOperation runs one S3 Tables manager operation against the
// filer. The operator talks to the filer the same way `weed shell` does, so
// the manager is marked trusted and the call runs as the admin account.
func (sa *SeaweedAdmin) ExecuteS3TablesOperation(ctx context.Context, operation string, req, resp interface{}) error {
	return sa.commandEnv.WithFilerClient(false, func(client filer_pb.SeaweedFilerClient) error {
		manager := s3tables.NewManager()
		manager.SetTrusted(true)
		return manager.Execute(ctx, s3tables.NewManagerClient(client), operation, req, resp, s3_constants.AccountAdminId)
	})
}
