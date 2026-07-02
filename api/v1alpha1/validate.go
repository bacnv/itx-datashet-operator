package v1alpha1

import (
	"fmt"
	"net/url"
	"regexp"

	"k8s.io/apimachinery/pkg/api/resource"
)

// S3 bucket naming: 3-63 chars, lowercase letters, digits, dots, hyphens,
// must start/end with letter or digit.
var bucketRe = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)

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
	return nil
}
