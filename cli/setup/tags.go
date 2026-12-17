package setup

import (
	"strings"
	"time"
)

// Default tags on every resource sluice creates.
const (
	TagManagedBy    = "managed-by"
	ManagedByValue  = "sluice"
	TagComponent    = "sluice:component"
	TagVersion      = "sluice:version"
	TagCreatedAt    = "sluice:created-at"
	TagName         = "Name" // security group only
	tagPrefixSluice = "sluice:"
)

// Values of TagComponent.
const (
	ComponentBucket        = "artifacts-bucket"
	ComponentLogGroup      = "log-group"
	ComponentBuildRole     = "build-role"
	ComponentExecutionRole = "execution-role"
	ComponentOperatorRole  = "connector-operator-role"
	ComponentSecurityGroup = "security-group"
	ComponentConnector     = "network-connector"
	ComponentImage         = "image"
)

// reservedTag reports whether a user tag key would override a sluice tag or
// use the prefix AWS keeps for itself.
func reservedTag(key string) bool {
	k := strings.ToLower(key)
	return k == TagManagedBy || k == strings.ToLower(TagName) ||
		strings.HasPrefix(k, tagPrefixSluice) || strings.HasPrefix(k, "aws:")
}

// defaultTags returns the tags for a new resource: the user's extra tags plus
// the sluice tags (which win; ParseConfig already rejects overrides).
func defaultTags(component, version string, now time.Time, extra map[string]string) map[string]string {
	t := make(map[string]string, len(extra)+4)
	for k, v := range extra {
		t[k] = v
	}
	t[TagManagedBy] = ManagedByValue
	t[TagComponent] = component
	t[TagVersion] = version
	t[TagCreatedAt] = now.UTC().Format(time.RFC3339)
	return t
}

// managed reports whether tags mark a resource as created by sluice.
func managed(tags map[string]string) bool {
	return tags[TagManagedBy] == ManagedByValue
}
