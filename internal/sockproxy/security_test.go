package sockproxy

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"path"
	"strings"
	"testing"

	"termiplus/internal/hometar"
	"termiplus/internal/naming"
)

// SP-07: edge cases of the create body. Either the request is refused or
// the forwarded body carries the proxy's own value.
func TestCreateForcedAndRefusedFields(t *testing.T) {
	name := naming.Container("u1", "default")

	m := goodCreate(name)
	m["Labels"] = map[string]string{naming.ManagedLabel: "false", naming.LabelUser: "u1"}
	hc(m)["MemorySwap"] = -1
	out, err := testRules.ValidateCreate(name, body(t, m))
	if err != nil {
		t.Fatalf("baseline with forced fields: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	h := got["HostConfig"].(map[string]any)
	if got["Labels"].(map[string]any)[naming.ManagedLabel] != naming.ManagedValue {
		t.Error("managed label not forced to true")
	}
	if h["MemorySwap"] != h["Memory"] {
		t.Errorf("MemorySwap %v not forced to Memory %v", h["MemorySwap"], h["Memory"])
	}
	if got["Hostname"] != "terminal" || h["ReadonlyRootfs"] != false || h["Privileged"] != false {
		t.Errorf("forced fields wrong: %v", got)
	}
	if rp := h["RestartPolicy"].(map[string]any); rp["Name"] != "no" {
		t.Errorf("restart policy %v", rp)
	}
	if lc := h["LogConfig"].(map[string]any); lc["Type"] != "json-file" {
		t.Errorf("log config %v", lc)
	}

	envs := make([]string, 33)
	for i := range envs {
		envs[i] = fmt.Sprintf("OPEN_TERMINAL_E%d=x", i)
	}
	refused := map[string]func(m map[string]any){
		"label value space": func(m map[string]any) { m["Labels"] = map[string]string{naming.LabelUser: "a b\n"} },
		"33 env entries":    func(m map[string]any) { m["Env"] = envs },
		"hostname":          func(m map[string]any) { m["Hostname"] = "evil" },
		"networking config": func(m map[string]any) {
			m["NetworkingConfig"] = map[string]any{"EndpointsConfig": map[string]any{"host": map[string]any{}}}
		},
		"cmd":             func(m map[string]any) { m["Cmd"] = []string{"sh"} },
		"volumes":         func(m map[string]any) { m["Volumes"] = map[string]any{"/x": map[string]any{}} },
		"readonly rootfs": func(m map[string]any) { hc(m)["ReadonlyRootfs"] = true },
		"restart policy":  func(m map[string]any) { hc(m)["RestartPolicy"] = map[string]any{"Name": "always"} },
		"log config":      func(m map[string]any) { hc(m)["LogConfig"] = map[string]any{"Type": "syslog"} },
	}
	for label, mutate := range refused {
		m := goodCreate(name)
		mutate(m)
		if _, err := testRules.ValidateCreate(name, body(t, m)); err == nil {
			t.Errorf("%s: accepted", label)
		}
	}

	big := `{"Image":"` + strings.Repeat("a", maxBody) + `"}`
	if _, err := testRules.ValidateCreate(name, strings.NewReader(big)); err == nil {
		t.Error("body above 64 KiB accepted")
	}
	b, _ := json.Marshal(goodCreate(name))
	if _, err := testRules.ValidateCreate(name, bytes.NewReader(append(append(b, '\n'), b...))); err == nil {
		t.Error("two JSON documents accepted")
	}

	// an archive helper named for u1 may not mount u2's home
	helper := naming.Archive("u1", "default")
	m = goodCreate(helper)
	mounts(m)[0]["Source"] = naming.Volume("u2", "default")
	if _, err := testRules.ValidateCreate(helper, body(t, m)); err == nil {
		t.Error("helper for u1 mounting u2's home accepted")
	}
}

// SP-08: whatever the filter lets through is plain content with clean
// relative names, no special bits, no PAX records, and nothing written
// through or linked to an earlier symlink.
func FuzzFilterHomeTar(f *testing.F) {
	type e = entry
	seeds := [][]entry{
		{e{tar.Header{Name: "dir/", Typeflag: tar.TypeDir, Mode: 0o755}, ""}, reg("dir/a.txt", "hello")},
		{e{tar.Header{Name: "link", Typeflag: tar.TypeSymlink, Linkname: "/etc/hostname"}, ""}},
		{reg("a", "x"), e{tar.Header{Name: "hard", Typeflag: tar.TypeLink, Linkname: "a"}, ""}},
		{e{tar.Header{Name: "suid", Typeflag: tar.TypeReg, Mode: 0o4755, PAXRecords: map[string]string{"SCHILY.xattr.security.capability": "x"}}, "#!"}},
		{e{tar.Header{Name: "l", Typeflag: tar.TypeSymlink, Linkname: "/etc"}, ""}, reg("l/passwd", "x")},
		{e{tar.Header{Name: "l", Typeflag: tar.TypeSymlink, Linkname: "/etc"}, ""}, e{tar.Header{Name: "h", Typeflag: tar.TypeLink, Linkname: "l"}, ""}},
		{e{tar.Header{Name: "a", Typeflag: tar.TypeSymlink, Linkname: "/"}, ""}, e{tar.Header{Name: "h", Typeflag: tar.TypeLink, Linkname: "a/etc"}, ""}},
		{reg("../x", "x")},
		{e{tar.Header{Name: "dev", Typeflag: tar.TypeChar, Devmajor: 1, Devminor: 3}, ""}},
	}
	for _, s := range seeds {
		f.Add(mkTar(&testing.T{}, s...).Bytes())
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		var out bytes.Buffer
		if filterHomeTar(bytes.NewReader(data), &out) != nil {
			return
		}
		symlinks := map[string]bool{}
		below := func(name string) bool {
			for p := name; p != "."; p = path.Dir(p) {
				if symlinks[p] {
					return true
				}
			}
			return false
		}
		tr := tar.NewReader(&out)
		for {
			h, err := tr.Next()
			if err == io.EOF {
				return
			}
			if err != nil {
				t.Fatalf("filter output unreadable: %v", err)
			}
			if n, ok := hometar.CleanName(h.Name); !ok || n != h.Name {
				t.Fatalf("unclean name %q", h.Name)
			}
			if h.Mode&0o6000 != 0 {
				t.Fatalf("%q keeps setuid/setgid: %o", h.Name, h.Mode)
			}
			for k := range h.PAXRecords {
				// path/linkpath records only carry long names
				if k != "path" && k != "linkpath" && k != "mtime" && k != "size" && k != "uid" && k != "gid" {
					t.Fatalf("%q carries PAX record %q", h.Name, k)
				}
			}
			if below(path.Dir(h.Name)) {
				t.Fatalf("%q lies below an earlier symlink", h.Name)
			}
			switch h.Typeflag {
			case tar.TypeReg, tar.TypeDir:
			case tar.TypeSymlink:
				symlinks[h.Name] = true
			case tar.TypeLink:
				if n, ok := hometar.CleanName(h.Linkname); !ok || n != h.Linkname || below(h.Linkname) {
					t.Fatalf("hard link %q -> %q", h.Name, h.Linkname)
				}
			default:
				t.Fatalf("%q has type %q", h.Name, h.Typeflag)
			}
		}
	})
}
