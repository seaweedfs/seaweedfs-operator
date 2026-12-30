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
	"fmt"

	seaweedv1 "github.com/seaweedfs/seaweedfs-operator/api/v1"
)

// tableBucketClientEndpoints returns the Iceberg REST catalog URL and the S3
// URL a client uses for the referenced cluster. catalogOK is false when the
// filer is not actually serving the catalog: Iceberg starts with embedded
// filer S3, and the operator only passes -s3 when spec.filer.s3.enabled.
func tableBucketClientEndpoints(sw *seaweedv1.Seaweed) (catalog, s3 string, catalogOK bool) {
	if tableBucketCatalogServed(sw) {
		port := sw.Spec.Filer.Iceberg.IcebergEffectivePort()
		catalog = fmt.Sprintf("http://%s-filer.%s.svc:%d", sw.Name, sw.Namespace, port)
		catalogOK = true
	}
	switch {
	case sw.Spec.S3 != nil:
		if s3HTTPSOnly(sw) {
			s3 = fmt.Sprintf("https://%s-s3.%s.svc:%d", sw.Name, sw.Namespace, s3HTTPSPort(sw))
		} else {
			s3 = fmt.Sprintf("http://%s-s3.%s.svc:%d", sw.Name, sw.Namespace, s3EffectivePort(sw))
		}
	case sw.Spec.Filer != nil && sw.Spec.Filer.S3 != nil && sw.Spec.Filer.S3.Enabled:
		s3 = fmt.Sprintf("http://%s-filer.%s.svc:%d", sw.Name, sw.Namespace, seaweedv1.FilerS3Port)
	}
	return catalog, s3, catalogOK
}

func tableBucketCatalogServed(sw *seaweedv1.Seaweed) bool {
	if sw.Spec.Filer == nil || sw.Spec.Filer.Iceberg == nil || !sw.Spec.Filer.Iceberg.Enabled {
		return false
	}
	return sw.Spec.Filer.S3 != nil && sw.Spec.Filer.S3.Enabled
}

func tableBucketCatalogUnavailableMessage(sw *seaweedv1.Seaweed) string {
	if sw.Spec.Filer == nil || sw.Spec.Filer.Iceberg == nil || !sw.Spec.Filer.Iceberg.Enabled {
		return "enable spec.filer.iceberg on the referenced Seaweed cluster so clients can reach the Iceberg REST catalog"
	}
	return "enable spec.filer.s3 so the filer starts the Iceberg REST catalog listener"
}
