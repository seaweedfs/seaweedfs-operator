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

	"sigs.k8s.io/controller-runtime/pkg/client"

	seaweedv1 "github.com/seaweedfs/seaweedfs-operator/api/v1"
)

// Table bucket names are global per Seaweed cluster. The oldest CR owns the
// name; later claimants conflict instead of sharing or taking over the bucket.

func tableBucketClaimants(ctx context.Context, c client.Client, self *seaweedv1.TableBucket, name string) ([]*seaweedv1.TableBucket, error) {
	var list seaweedv1.TableBucketList
	if err := c.List(ctx, &list); err != nil {
		return nil, err
	}
	cluster := seaweedRefKey(self.Spec.SeaweedRef, self.Namespace)
	var out []*seaweedv1.TableBucket
	for i := range list.Items {
		peer := &list.Items[i]
		if peer.Namespace == self.Namespace && peer.Name == self.Name {
			continue
		}
		if !peer.DeletionTimestamp.IsZero() && peer.Status.TableBucketName == "" {
			continue
		}
		if peer.ResolvedName() != name || seaweedRefKey(peer.Spec.SeaweedRef, peer.Namespace) != cluster {
			continue
		}
		holds := peer.Status.TableBucketName == name
		if !holds {
			// A peer not permitted to reference the cluster can never
			// provision, so it must not squat a name others could use.
			// Recorded ownership stays protected even if the grant is
			// later revoked.
			permitted, err := seaweedRefPermitted(ctx, c, peer.Spec.SeaweedRef, kindTableBucket, peer.Namespace)
			if err != nil {
				return nil, err
			}
			if !permitted {
				continue
			}
		}
		out = append(out, peer)
	}
	return out, nil
}

// tableBucketConflict returns the TableBucket that keeps self from using name:
// the one that recorded it, whatever its age, else the oldest claimant.
func tableBucketConflict(ctx context.Context, c client.Client, self *seaweedv1.TableBucket, name string) (*seaweedv1.TableBucket, error) {
	if self.Status.TableBucketName == name {
		return nil, nil
	}
	peers, err := tableBucketClaimants(ctx, c, self, name)
	if err != nil {
		return nil, err
	}
	var winner *seaweedv1.TableBucket
	for _, peer := range peers {
		if peer.Status.TableBucketName == name {
			return peer, nil
		}
		if winner == nil || claimPrecedes(peer, winner) {
			winner = peer
		}
	}
	if winner == nil || claimPrecedes(self, winner) {
		return nil, nil
	}
	return winner, nil
}
