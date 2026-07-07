package v1alpha1

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"k8s.io/apimachinery/pkg/api/resource"
)

// S3 bucket naming: 3-63 chars, lowercase letters, digits, dots, hyphens,
// must start/end with letter or digit.
var bucketRe = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)

var deniedMountOptionKeys = map[string]struct{}{
	"no-systemd":    {},
	"log-file":      {},
	"cache":         {},
	"shared-config": {},
}

// ValidateSpec covers what CRD schema validation cannot express.
func ValidateSpec(d *Dataset) error {
	if !bucketRe.MatchString(d.Spec.Bucket) {
		return fmt.Errorf("bucket %q violates S3 bucket naming rules", d.Spec.Bucket)
	}
	u, err := url.Parse(d.Spec.Endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("endpoint %q is not a valid http(s) URL", d.Spec.Endpoint)
	}
	if _, err := resource.ParseQuantity(d.Spec.Storage); err != nil {
		return fmt.Errorf("storage %q is not a valid quantity: %w", d.Spec.Storage, err)
	}
	for _, opt := range d.Spec.MountOptions {
		if _, denied := deniedMountOptionKeys[mountOptionKey(opt)]; denied {
			return fmt.Errorf("mountOptions contains unsupported GeeseFS option %q", opt)
		}
	}
	return nil
}

// mountOptionKey normalizes a GeeseFS option to its key, handling both
// "--key value" and "--key=value" forms.
func mountOptionKey(opt string) string {
	key := strings.TrimLeft(opt, "-")
	if i := strings.IndexByte(key, '='); i >= 0 {
		key = key[:i]
	}
	return key
}
