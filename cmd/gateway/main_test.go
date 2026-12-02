package main

import (
	"os"
	"os/exec"
	"testing"
)

// The export cap follows the home quota unless it is set; a home within
// its quota then always fits.
func TestExportMaxBytes(t *testing.T) {
	for _, c := range []struct {
		export, home string
		want         int64
	}{
		{"", "", 0},
		{"0", "20G", 0},
		{"25G", "", 25 << 30},
		{"1T", "20G", 1 << 40},
		{"", "8G", 8<<30 + 1<<30 + 64<<20},
		{"", "0", 64 << 20},
	} {
		t.Setenv("EXPORT_MAX_BYTES", c.export)
		t.Setenv("HOME_VOLUME_SIZE", c.home)
		if got := exportMaxBytes(); got != c.want {
			t.Errorf("EXPORT_MAX_BYTES=%q HOME_VOLUME_SIZE=%q: %d, want %d", c.export, c.home, got, c.want)
		}
	}
}

// A size that does not parse stops the gateway; it never means "no cap".
func TestExportMaxBytesInvalidExits(t *testing.T) {
	if os.Getenv("TP_TEST_CHILD") == "1" {
		exportMaxBytes()
		os.Exit(0)
	}
	for _, env := range [][]string{
		{"EXPORT_MAX_BYTES=25GB", "HOME_VOLUME_SIZE="},
		{"EXPORT_MAX_BYTES=", "HOME_VOLUME_SIZE=-1"},
	} {
		cmd := exec.Command(os.Args[0], "-test.run=^TestExportMaxBytesInvalidExits$")
		cmd.Env = append(os.Environ(), append([]string{"TP_TEST_CHILD=1"}, env...)...)
		out, err := cmd.CombinedOutput()
		if ee, ok := err.(*exec.ExitError); !ok || ee.Success() {
			t.Errorf("%q: want non-zero exit, got err=%v out=%q", env, err, out)
		}
	}
}
