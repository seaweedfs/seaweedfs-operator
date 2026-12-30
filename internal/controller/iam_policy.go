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
	"encoding/json"
	"fmt"
	"strings"

	seaweedv1 "github.com/seaweedfs/seaweedfs-operator/api/v1"
	s3policyengine "github.com/seaweedfs/seaweedfs/weed/s3api/policy_engine"
)

// policyDocumentVersion is the AWS IAM policy language version stamped on
// documents the operator assembles from structured statements.
const policyDocumentVersion = "2012-10-17"

// s3ARNPrefix is the SeaweedFS/AWS S3 resource ARN prefix. Bucket-relative
// resource shorthand is expanded against it.
const s3ARNPrefix = "arn:aws:s3:::"

// policyDocument / policyStatement mirror the subset of the AWS policy
// document JSON that the SeaweedFS policy engine consumes. Actions and
// resources are emitted as arrays, which the engine's StringOrStringSlice
// parser accepts.
type policyDocument struct {
	Version   string            `json:"Version"`
	Statement []policyStatement `json:"Statement"`
}

type policyStatement struct {
	Sid      string   `json:"Sid,omitempty"`
	Effect   string   `json:"Effect"`
	Action   []string `json:"Action"`
	Resource []string `json:"Resource"`
}

// buildPolicyDocument resolves an S3PolicySpec to the JSON document string the
// IAM PutPolicy API expects. When spec.policyDocument is set it is returned
// verbatim (after a validity check); otherwise the structured statements are
// assembled, expanding bucket-relative resource shorthand into S3 ARNs.
func buildPolicyDocument(spec *seaweedv1.S3PolicySpec) (string, error) {
	if strings.TrimSpace(spec.PolicyDocument) != "" {
		// Round-trip to confirm it is valid JSON before we hand it to the
		// IAM service, so an obvious typo fails on this CR rather than
		// silently producing an unusable policy.
		var probe map[string]any
		if err := json.Unmarshal([]byte(spec.PolicyDocument), &probe); err != nil {
			return "", fmt.Errorf("policyDocument is not valid JSON: %w", err)
		}
		return spec.PolicyDocument, nil
	}

	if len(spec.Statements) == 0 && len(spec.TableBucketAccess) == 0 {
		return "", fmt.Errorf("policy has neither statements, tableBucketAccess, nor policyDocument")
	}

	doc := policyDocument{Version: policyDocumentVersion}
	for i, st := range spec.Statements {
		if len(st.Actions) == 0 {
			return "", fmt.Errorf("statement %d has no actions", i)
		}
		if len(st.Resources) == 0 {
			return "", fmt.Errorf("statement %d has no resources", i)
		}
		doc.Statement = append(doc.Statement, policyStatement{
			Sid:      st.Sid,
			Effect:   string(st.Effect),
			Action:   normalizeActions(st.Actions),
			Resource: expandResources(st.Resources),
		})
	}
	for i, grant := range spec.TableBucketAccess {
		stmts, err := tableBucketAccessStatements(grant)
		if err != nil {
			return "", fmt.Errorf("tableBucketAccess %d: %w", i, err)
		}
		doc.Statement = append(doc.Statement, stmts...)
	}

	out, err := json.Marshal(doc)
	if err != nil {
		return "", fmt.Errorf("marshal policy document: %w", err)
	}
	return string(out), nil
}

// retainedStatementSid marks statements a reclaimPolicy=Retain binding left
// in a bucket policy on deletion. The marker rides inside the stored
// document so later merges — which rebuild it from live bindings alone —
// keep carrying the retained grant until it is removed out of band.
const retainedStatementSid = "seaweedfs:retained:"

// mergedStatements concatenates the raw statements of several policy
// documents, dropping duplicates (compared after JSON canonicalization).
func mergedStatements(docs []string) ([]json.RawMessage, error) {
	var statements []json.RawMessage
	seen := map[string]struct{}{}
	for _, doc := range docs {
		parsed, err := policyStatements(doc)
		if err != nil {
			return nil, fmt.Errorf("contributor policy is not valid JSON: %w", err)
		}
		for _, raw := range parsed {
			var canonical any
			if err := json.Unmarshal(raw, &canonical); err != nil {
				return nil, fmt.Errorf("contributor statement is not valid JSON: %w", err)
			}
			key, err := json.Marshal(canonical)
			if err != nil {
				return nil, err
			}
			if _, dup := seen[string(key)]; dup {
				continue
			}
			seen[string(key)] = struct{}{}
			statements = append(statements, raw)
		}
	}
	return statements, nil
}

// policyStatements extracts the raw statements of a policy document.
func policyStatements(doc string) ([]json.RawMessage, error) {
	var parsed struct {
		Statement []json.RawMessage `json:"Statement"`
	}
	if err := json.Unmarshal([]byte(doc), &parsed); err != nil {
		return nil, err
	}
	return parsed.Statement, nil
}

// assemblePolicyDocument marshals statements into a policy document.
func assemblePolicyDocument(statements []json.RawMessage) (string, error) {
	out, err := json.Marshal(struct {
		Version   string            `json:"Version"`
		Statement []json.RawMessage `json:"Statement"`
	}{policyDocumentVersion, statements})
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// retainedStatements returns the statements an earlier Retain deletion
// marked in the stored bucket document — anything else stored is ignored,
// and an unparseable document counts as empty since it gets overwritten
// anyway. Removing a contributor never reaps retained grants.
func retainedStatements(stored []byte) ([]json.RawMessage, error) {
	if len(stored) == 0 {
		return nil, nil
	}
	storedStatements, err := policyStatements(string(stored))
	if err != nil {
		return nil, nil
	}
	var out []json.RawMessage
	for _, raw := range storedStatements {
		var st struct {
			Sid string `json:"Sid"`
		}
		if err := json.Unmarshal(raw, &st); err != nil {
			return nil, err
		}
		if strings.HasPrefix(st.Sid, retainedStatementSid) {
			out = append(out, raw)
		}
	}
	return out, nil
}

// canonStatement returns a statement's canonical JSON (sorted keys, no
// whitespace) and its decoded form.
func canonStatement(raw json.RawMessage) (string, map[string]any, error) {
	var st map[string]any
	if err := json.Unmarshal(raw, &st); err != nil {
		return "", nil, err
	}
	canon, err := json.Marshal(st)
	return string(canon), st, err
}

// restampRetained marks doc's statements as retained inside the stored
// policy: every stored statement matching one of the document's is replaced
// by a copy carrying the retained Sid marker, marked copies already present
// are kept, and owned statements missing from the stored document are
// appended marked — so a retried deletion changes nothing. Markers keep the
// statement's original Sid unless that would push the document past the
// bucket policy limit, in which case the bare prefix is used: a mark that
// cannot fit must not keep a deletion pending forever.
func restampRetained(stored, doc string) (string, error) {
	out, err := restampRetainedMarked(stored, doc, func(sid string) string {
		return retainedStatementSid + sid
	})
	if err != nil || len(out) <= s3policyengine.MaxBucketPolicySize {
		return out, err
	}
	return restampRetainedMarked(stored, doc, func(string) string {
		return retainedStatementSid
	})
}

// retainedMarkGrowth returns the most a compact restamp of doc's statements
// can add to a stored document: a Sid shorter than the marker grows to fit
// it, and a statement without a Sid grows a whole new field. A Retain
// binding reserves that room when its policy applies so the deletion-time
// restamp is guaranteed to fit.
func retainedMarkGrowth(doc string) (int, error) {
	stmts, err := policyStatements(doc)
	if err != nil {
		return 0, err
	}
	growth := 0
	for _, raw := range stmts {
		_, st, err := canonStatement(raw)
		if err != nil {
			return 0, err
		}
		if sid, ok := st["Sid"].(string); ok {
			if d := len(retainedStatementSid) - len(sid); d > 0 {
				growth += d
			}
		} else {
			growth += len(`"Sid":"` + retainedStatementSid + `",`)
		}
	}
	return growth, nil
}

// restampRetainedMarked restamps owned statements with mark applied to
// their Sid. Statements match on their content minus Sid — the mark rewrites
// it — so copies already marked by an earlier pass, in either form, are
// recognized and kept instead of duplicated.
func restampRetainedMarked(stored, doc string, mark func(string) string) (string, error) {
	var storedStmts []json.RawMessage
	if strings.TrimSpace(stored) != "" {
		var err error
		if storedStmts, err = policyStatements(stored); err != nil {
			return "", err
		}
	}
	ownStmts, err := policyStatements(doc)
	if err != nil {
		return "", err
	}
	sidlessKey := func(raw json.RawMessage) (string, error) {
		_, st, err := canonStatement(raw)
		if err != nil {
			return "", err
		}
		delete(st, "Sid")
		key, err := json.Marshal(st)
		return string(key), err
	}
	marked := map[string]json.RawMessage{} // own statement key -> marked copy
	var order []string
	for _, raw := range ownStmts {
		key, err := sidlessKey(raw)
		if err != nil {
			return "", err
		}
		_, st, err := canonStatement(raw)
		if err != nil {
			return "", err
		}
		sid, _ := st["Sid"].(string)
		st["Sid"] = mark(sid)
		mraw, err := json.Marshal(st)
		if err != nil {
			return "", err
		}
		marked[key] = mraw
		order = append(order, key)
	}
	found := map[string]bool{}
	seen := map[string]struct{}{}
	var out []json.RawMessage
	keep := func(raw json.RawMessage) error {
		canon, _, err := canonStatement(raw)
		if err != nil {
			return err
		}
		if _, dup := seen[canon]; dup {
			return nil
		}
		seen[canon] = struct{}{}
		out = append(out, raw)
		return nil
	}
	for _, raw := range storedStmts {
		key, err := sidlessKey(raw)
		if err != nil {
			return "", err
		}
		_, st, err := canonStatement(raw)
		if err != nil {
			return "", err
		}
		sid, _ := st["Sid"].(string)
		if strings.HasPrefix(sid, retainedStatementSid) {
			// already marked on an earlier pass
			if _, own := marked[key]; own {
				found[key] = true
			}
			if err := keep(raw); err != nil {
				return "", err
			}
			continue
		}
		if m, own := marked[key]; own {
			// unmarked owned statement: restamp it
			if err := keep(m); err != nil {
				return "", err
			}
			found[key] = true
		} else if err := keep(raw); err != nil {
			return "", err
		}
	}
	for _, key := range order {
		if !found[key] {
			if err := keep(marked[key]); err != nil {
				return "", err
			}
		}
	}
	return assemblePolicyDocument(out)
}

// normalizeActions accepts the bare wildcard "*" as a friendly alias for the
// S3 service wildcard "s3:*"; every other action is passed through unchanged
// so callers can use any valid S3 action string.
func normalizeActions(actions []string) []string {
	out := make([]string, 0, len(actions))
	for _, a := range actions {
		if a == "*" {
			a = "s3:*"
		}
		out = append(out, a)
	}
	return out
}

const s3TablesARNPrefix = "arn:aws:s3tables:*:*:bucket/"

var (
	tableBucketReadCatalogActions = []string{
		"s3tables:GetTableBucket",
		"s3tables:ListNamespaces",
		"s3tables:GetNamespace",
		"s3tables:ListTables",
		"s3tables:GetTable",
		"s3tables:GetTableMetadataLocation",
		"s3tables:GetTableData",
		"s3tables:GetView",
		"s3tables:ListViews",
	}
	tableBucketWriteCatalogActions = []string{
		"s3tables:CreateNamespace",
		"s3tables:DeleteNamespace",
		"s3tables:UpdateNamespace",
		"s3tables:CreateTable",
		"s3tables:UpdateTable",
		"s3tables:DeleteTable",
		"s3tables:RenameTable",
		"s3tables:PutTableData",
		"s3tables:UpdateTableMetadataLocation",
		"s3tables:CreateView",
		"s3tables:UpdateView",
		"s3tables:DeleteView",
		"s3tables:RenameView",
	}
	tableBucketReadObjectActions = []string{
		"s3:ListBucket",
		"s3:GetBucketLocation",
		"s3:GetObject",
		"s3:GetObjectVersion",
	}
	tableBucketWriteObjectActions = []string{
		"s3:PutObject",
		"s3:DeleteObject",
		"s3:AbortMultipartUpload",
		"s3:ListBucketMultipartUploads",
		"s3:ListMultipartUploadParts",
	}
)

func tableBucketAccessStatements(grant seaweedv1.S3PolicyTableBucketAccess) ([]policyStatement, error) {
	name := strings.TrimSpace(grant.TableBucket)
	if name == "" {
		return nil, fmt.Errorf("tableBucket is required")
	}
	catalog := append([]string{}, tableBucketReadCatalogActions...)
	objects := append([]string{}, tableBucketReadObjectActions...)
	switch grant.Access {
	case seaweedv1.TableBucketAccessReadOnly:
	case seaweedv1.TableBucketAccessReadWrite:
		catalog = append(catalog, tableBucketWriteCatalogActions...)
		objects = append(objects, tableBucketWriteObjectActions...)
	default:
		return nil, fmt.Errorf("access must be ReadOnly or ReadWrite")
	}
	sid := "tablebucket-" + name + "-" + strings.ToLower(string(grant.Access))
	return []policyStatement{
		{
			Sid:      sid + "-catalog",
			Effect:   string(seaweedv1.S3PolicyEffectAllow),
			Action:   catalog,
			Resource: []string{s3TablesARNPrefix + name, s3TablesARNPrefix + name + "/*"},
		},
		{
			Sid:      sid + "-objects",
			Effect:   string(seaweedv1.S3PolicyEffectAllow),
			Action:   objects,
			Resource: []string{s3ARNPrefix + name, s3ARNPrefix + name + "/*"},
		},
	}, nil
}

// expandResources turns each resource entry into a full S3 ARN. Entries that
// already start with "arn:" are kept verbatim, the bare wildcard "*" is passed
// through (it matches all resources), and everything else is treated as a
// bucket-relative path and prefixed with arn:aws:s3:::.
func expandResources(resources []string) []string {
	out := make([]string, 0, len(resources))
	for _, r := range resources {
		switch {
		case r == "*":
			out = append(out, "*")
		case strings.HasPrefix(r, "arn:"):
			out = append(out, r)
		default:
			out = append(out, s3ARNPrefix+r)
		}
	}
	return out
}
