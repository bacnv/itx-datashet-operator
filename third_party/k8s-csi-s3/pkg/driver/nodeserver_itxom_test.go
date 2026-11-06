package driver

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/container-storage-interface/spec/lib/go/csi"
	mount "k8s.io/mount-utils"
)

func TestVolumeBucketPrefix(t *testing.T) {
	for _, tc := range []struct {
		id   string
		ctx  map[string]string
		b, p string
	}{
		{"itxom-uid-1", map[string]string{bucketAttr: "ml-data", prefixAttr: "t/"}, "ml-data", "t/"},
		{"itxom-uid-2", map[string]string{bucketAttr: "ml-data"}, "ml-data", ""},
		{"ml-data/t/", nil, "ml-data", "t/"},                                // legacy itxom PV
		{"ml-data", map[string]string{"mounter": "geesefs"}, "ml-data", ""}, // upstream
	} {
		if b, p := volumeBucketPrefix(tc.id, tc.ctx); b != tc.b || p != tc.p {
			t.Errorf("%s: got %q,%q want %q,%q", tc.id, b, p, tc.b, tc.p)
		}
	}
}

// Real bind mounts: needs root (run with sudo -E go test -run TestNodePublishReadOnly).
func TestNodePublishReadOnly(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root for real mounts")
	}
	m := mount.New("")
	dir := t.TempDir()
	staging := filepath.Join(dir, "staging")
	_ = os.MkdirAll(staging, 0o755)
	if err := m.Mount("tmpfs", staging, "tmpfs", nil); err != nil {
		t.Fatal(err)
	}
	ro, rw, rox := filepath.Join(dir, "ro"), filepath.Join(dir, "rw"), filepath.Join(dir, "rox")
	t.Cleanup(func() {
		for _, p := range []string{ro, rw, rox, staging} {
			_ = m.Unmount(p)
		}
	})

	ns := &nodeServer{}
	publish := func(target string, readonly bool, mode csi.VolumeCapability_AccessMode_Mode) {
		t.Helper()
		_, err := ns.NodePublishVolume(context.Background(), &csi.NodePublishVolumeRequest{
			VolumeId: "itxom-uid", StagingTargetPath: staging, TargetPath: target, Readonly: readonly,
			VolumeCapability: &csi.VolumeCapability{
				AccessType: &csi.VolumeCapability_Mount{Mount: &csi.VolumeCapability_MountVolume{}},
				AccessMode: &csi.VolumeCapability_AccessMode{Mode: mode},
			},
		})
		if err != nil {
			t.Fatalf("publish %s: %v", target, err)
		}
	}
	canWrite := func(p string) bool {
		return os.WriteFile(filepath.Join(p, "probe"), []byte("x"), 0o644) == nil
	}

	publish(ro, true, csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER)
	publish(ro, true, csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER) // idempotent
	publish(rw, false, csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER)
	publish(rox, false, csi.VolumeCapability_AccessMode_MULTI_NODE_READER_ONLY)
	if canWrite(ro) || canWrite(rox) {
		t.Fatal("readonly target is writable")
	}
	if !canWrite(rw) || !canWrite(staging) {
		t.Fatal("RW target / shared staging must stay writable")
	}
	// The ro flag must be on a mount of its own; staging stays rw.
	if !readOnlyMount(t, ro) || readOnlyMount(t, rw) || readOnlyMount(t, staging) {
		t.Fatal("unexpected ro flags in mount table")
	}
}

func readOnlyMount(t *testing.T, path string) bool {
	t.Helper()
	mps, err := mount.New("").List()
	if err != nil {
		t.Fatal(err)
	}
	ro := false
	for _, mp := range mps { // last entry for a path is the visible one
		if mp.Path == path {
			ro = false
			for _, o := range mp.Opts {
				ro = ro || o == "ro"
			}
		}
	}
	return ro
}
