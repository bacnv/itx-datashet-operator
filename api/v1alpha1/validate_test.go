package v1alpha1

import "testing"

func valid() *Dataset {
	return &Dataset{Spec: DatasetSpec{
		Bucket: "ml-data", Endpoint: "https://s3.example.com",
		CredentialsSecret: "s3-creds", Storage: "5Gi",
	}}
}

func TestValidateSpec(t *testing.T) {
	cases := []struct {
		name    string
		mutate  func(*Dataset)
		wantErr bool
	}{
		{"valid", func(d *Dataset) {}, false},
		{"bad bucket chars", func(d *Dataset) { d.Spec.Bucket = "Bad_Bucket!" }, true},
		{"bucket too short", func(d *Dataset) { d.Spec.Bucket = "ab" }, true},
		{"endpoint not URL", func(d *Dataset) { d.Spec.Endpoint = "not a url" }, true},
		{"endpoint bad scheme", func(d *Dataset) { d.Spec.Endpoint = "ftp://x.com" }, true},
		{"bad storage quantity", func(d *Dataset) { d.Spec.Storage = "5Gigs" }, true},
		{"safe geesefs options", func(d *Dataset) { d.Spec.MountOptions = []string{"--dir-mode", "0777", "--file-mode=0666"} }, false},
		{"reject no systemd", func(d *Dataset) { d.Spec.MountOptions = []string{"--no-systemd"} }, true},
		{"reject log file", func(d *Dataset) { d.Spec.MountOptions = []string{"--log-file", "/tmp/geesefs.log"} }, true},
		{"reject cache equals", func(d *Dataset) { d.Spec.MountOptions = []string{"--cache=/host/path"} }, true},
		{"reject shared config", func(d *Dataset) { d.Spec.MountOptions = []string{"--shared-config", "/host/config"} }, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := valid()
			c.mutate(d)
			err := ValidateSpec(d)
			if (err != nil) != c.wantErr {
				t.Fatalf("ValidateSpec() error = %v, wantErr %v", err, c.wantErr)
			}
		})
	}
}
