package kubernetes

import _ "embed"

// DemoSnapshot is a qb.schema/v1 snapshot that fits DemoResources, ready to
// upload for a datasource with the tenant column "namespace".
//
//go:embed demo_snapshot.json
var DemoSnapshot []byte

// DemoResources maps pods and deployments of clusters that label their
// objects with app and tier.
func DemoResources() map[string]Resource {
	return map[string]Resource{
		"cluster.pods": {APIVersion: "v1", Plural: "pods", Columns: map[string]Column{
			"namespace":  {Field: namespaceField},
			"name":       {Field: nameField},
			"phase":      {Field: "status.phase", Selectable: true},
			"node":       {Field: "spec.nodeName", Selectable: true},
			"app":        {Label: "app"},
			"tier":       {Label: "tier"},
			"created_at": {Field: "metadata.creationTimestamp"},
		}},
		"cluster.deployments": {APIVersion: "apps/v1", Plural: "deployments", Columns: map[string]Column{
			"namespace":  {Field: namespaceField},
			"name":       {Field: nameField},
			"app":        {Label: "app"},
			"replicas":   {Field: "spec.replicas"},
			"created_at": {Field: "metadata.creationTimestamp"},
		}},
	}
}
