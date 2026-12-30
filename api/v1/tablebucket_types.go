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

package v1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// TableBucketReclaimPolicy controls what happens to the underlying SeaweedFS
// table bucket when the TableBucket CR is removed.
// +kubebuilder:validation:Enum=Retain;Delete
type TableBucketReclaimPolicy string

const (
	// TableBucketReclaimRetain leaves the table bucket and its tables in
	// place when the CR is deleted. This is the default.
	TableBucketReclaimRetain TableBucketReclaimPolicy = "Retain"

	// TableBucketReclaimDelete deletes the table bucket after the CR is
	// removed. SeaweedFS refuses the delete while namespaces or tables
	// remain; the controller retries until the bucket is empty.
	TableBucketReclaimDelete TableBucketReclaimPolicy = "Delete"
)

// TableBucketSpec defines the desired state of a SeaweedFS Iceberg table
// bucket (S3 Tables).
//
// Table bucket names are global to a Seaweed cluster. The oldest CR claiming
// a name owns it; later claimants stay Failed with a Conflict condition and
// never create, modify, or delete the bucket.
//
// +kubebuilder:validation:XValidation:rule="!has(oldSelf.seaweedRef) || self.seaweedRef == oldSelf.seaweedRef",message="seaweedRef is immutable"
// +kubebuilder:validation:XValidation:rule="!has(oldSelf.name) || has(self.name)",message="table bucket name cannot be removed once set"
// +kubebuilder:validation:XValidation:rule="!has(self.name) || (!self.name.startsWith('aws') && !self.name.startsWith('xn--') && !self.name.startsWith('sthree-') && !self.name.startsWith('amzn-s3-demo-') && !self.name.endsWith('-s3alias') && !self.name.endsWith('--ol-s3') && !self.name.endsWith('--x-s3') && !self.name.endsWith('--table-s3'))",message="table bucket name uses a reserved SeaweedFS prefix or suffix"
type TableBucketSpec struct {
	// SeaweedRef points at the Seaweed CR that hosts this table bucket.
	// Immutable; moving a table bucket between clusters is not supported.
	// A cross-namespace reference is denied unless a ResourceReferenceGrant
	// in the target Seaweed's namespace permits it.
	// +kubebuilder:validation:Required
	SeaweedRef SeaweedReference `json:"seaweedRef"`

	// Name is the S3 Tables bucket name. Defaults to .metadata.name. Must
	// satisfy the SeaweedFS table-bucket naming rules: 3-63 characters,
	// lowercase alphanumeric and hyphen, starting and ending with an
	// alphanumeric character. Dots are not allowed.
	// Immutable once set.
	// +optional
	// +kubebuilder:validation:Pattern=`^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$`
	// +kubebuilder:validation:XValidation:rule="oldSelf == '' || self == oldSelf",message="table bucket name is immutable once set"
	Name string `json:"name,omitempty"`

	// ReclaimPolicy controls what happens to the underlying table bucket
	// when this CR is deleted. Defaults to Retain.
	// +optional
	// +kubebuilder:default:=Retain
	ReclaimPolicy TableBucketReclaimPolicy `json:"reclaimPolicy,omitempty"`
}

// TableBucketPhase summarises the table bucket's lifecycle.
// +kubebuilder:validation:Enum=Pending;Ready;Failed;Terminating
type TableBucketPhase string

const (
	TableBucketPhasePending     TableBucketPhase = "Pending"
	TableBucketPhaseReady       TableBucketPhase = "Ready"
	TableBucketPhaseFailed      TableBucketPhase = "Failed"
	TableBucketPhaseTerminating TableBucketPhase = "Terminating"
)

// Condition types emitted by the TableBucket controller.
const (
	TableBucketConditionReady               = "Ready"
	TableBucketConditionClusterReachable    = "ClusterReachable"
	TableBucketConditionClusterRefForbidden = "ClusterRefForbidden"
	TableBucketConditionCatalogAvailable    = "CatalogAvailable"
	TableBucketConditionAlreadyExists       = "TableBucketAlreadyExists"
	TableBucketConditionConflict            = "Conflict"
	TableBucketConditionDeleteBlocked       = "DeleteBlocked"
)

// TableBucketStatus reflects the observed state of the table bucket and the
// endpoints a client needs to connect.
type TableBucketStatus struct {
	// ObservedGeneration is the .metadata.generation last reconciled.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// Phase is a coarse summary of the table bucket's lifecycle.
	// +optional
	Phase TableBucketPhase `json:"phase,omitempty"`

	// Conditions are the structured per-aspect state signals.
	// +optional
	// +patchMergeKey=type
	// +patchStrategy=merge
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty" patchStrategy:"merge" patchMergeKey:"type"`

	// TableBucketName is the resolved name used on the cluster (Spec.Name
	// or the metadata.name fallback). Recorded on first successful create
	// and used as the ownership claim: a CR that never recorded a name
	// does not own a bucket and will not delete one.
	// +optional
	TableBucketName string `json:"tableBucketName,omitempty"`

	// Warehouse is the Iceberg warehouse identifier for this table bucket.
	// Clients pass it as warehouse=<name> or warehouse=s3://<name>/.
	// +optional
	Warehouse string `json:"warehouse,omitempty"`

	// ARN is the S3 Tables ARN of the bucket, as returned by SeaweedFS.
	// +optional
	ARN string `json:"arn,omitempty"`

	// CatalogEndpoint is the Iceberg REST catalog base URL, for example
	// http://seaweed-sample-filer.seaweedfs.svc:8181. Empty until the
	// referenced cluster enables spec.filer.iceberg.
	// +optional
	CatalogEndpoint string `json:"catalogEndpoint,omitempty"`

	// S3Endpoint is the S3 API base URL clients use for table data.
	// +optional
	S3Endpoint string `json:"s3Endpoint,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:resource:shortName=swtb,categories=seaweedfs
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Cluster",type=string,JSONPath=`.spec.seaweedRef.name`
// +kubebuilder:printcolumn:name="Bucket",type=string,JSONPath=`.status.tableBucketName`
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Catalog",type=string,JSONPath=`.status.catalogEndpoint`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
// +kubebuilder:validation:XValidation:rule="has(self.spec.name) || self.metadata.name.matches('^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$')",message="when spec.name is unset, metadata.name must satisfy the table bucket naming rules (3-63 chars, lowercase alnum/hyphen)"
// +kubebuilder:validation:XValidation:rule="has(self.spec.name) || (!self.metadata.name.startsWith('aws') && !self.metadata.name.startsWith('xn--') && !self.metadata.name.startsWith('sthree-') && !self.metadata.name.startsWith('amzn-s3-demo-') && !self.metadata.name.endsWith('-s3alias') && !self.metadata.name.endsWith('--ol-s3') && !self.metadata.name.endsWith('--x-s3') && !self.metadata.name.endsWith('--table-s3'))",message="when spec.name is unset, metadata.name must not use a reserved SeaweedFS prefix or suffix"

// TableBucket provisions an Iceberg table bucket on a Seaweed cluster.
//
// The controller never adopts a table bucket it did not create. A name that
// already exists on the cluster is refused, and deletion only removes a
// bucket this resource recorded in status.tableBucketName.
type TableBucket struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   TableBucketSpec   `json:"spec,omitempty"`
	Status TableBucketStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// TableBucketList contains a list of TableBucket.
type TableBucketList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []TableBucket `json:"items"`
}

func init() {
	SchemeBuilder.Register(&TableBucket{}, &TableBucketList{})
}

// ResolvedName returns spec.name when set, otherwise metadata.name.
func (t *TableBucket) ResolvedName() string {
	if t.Spec.Name != "" {
		return t.Spec.Name
	}
	return t.Name
}
