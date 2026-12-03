package sockproxy

import (
	"encoding/json"
	"strings"
	"testing"

	"termiplus/internal/naming"
)

var fuzzRules = Rules{
	Image:          "registry.local/ot-terminal@sha256:abc",
	ExtraImages:    []string{"registry.local/other:1"},
	Runtimes:       map[string]bool{"runsc": true, "sysbox-runc": true},
	Network:        "ot-sandbox",
	OfflineNetwork: "ot-offline",
	MaxMemory:      4 << 30,
	MaxNanoCPUs:    4e9,
	MaxPids:        1024,
	AllowedDNS:     "172.30.0.3",
	HomeVolumeSize: "20G",
	RootfsSize:     "10G",
}

// FuzzValidateCreate sends hostile create bodies. Whatever the validator
// accepts must forward a body with the hardening fields forced: not
// privileged, an allowed runtime and network, bounded limits, no mount except
// the user's own home volume, and no key the validator did not rebuild.
func FuzzValidateCreate(f *testing.F) {
	name := naming.Container("u1", "default")
	eph := naming.Ephemeral("u1", "s1", "default")
	arch := naming.Archive("u1", "default")
	good := func(n string) string {
		b, _ := json.Marshal(goodCreate(n))
		return string(b)
	}
	f.Add(name, good(name))
	f.Add(eph, strings.Replace(good(name), `"Mounts":[{"Source":"`+naming.Volume("u1", "default")+`","Target":"/home/user","Type":"volume"}],`, "", 1))
	f.Add(arch, good(arch))
	f.Add(name, `{"Image":"registry.local/ot-terminal@sha256:abc","HostConfig":{"Privileged":true}}`)
	f.Add(name, `{"Image":"registry.local/ot-terminal@sha256:abc","HostConfig":{"Binds":["/:/host"]}}`)
	f.Add(name, strings.Replace(good(name), `"Type":"volume"`, `"Type":"bind"`, 1))
	f.Add(name, strings.Replace(good(name), `"ot-sandbox"`, `"host"`, 1))
	f.Add(name, strings.Replace(good(name), `"runsc"`, `"runc"`, 1))
	f.Add(name, strings.Replace(good(name), `OPEN_TERMINAL_API_KEY=secret`, "OPEN_TERMINAL_X=a\\nLD_PRELOAD=/x", 1))
	f.Add(name, strings.Replace(good(name), `"Memory":1073741824`, `"Memory":-1`, 1))
	f.Add(name, good(name)+`{}`)
	f.Add("../etc", good(name))
	f.Add(name, ``)
	f.Fuzz(func(t *testing.T, cname, in string) {
		out, err := fuzzRules.ValidateCreate(cname, strings.NewReader(in))
		if err != nil {
			return
		}
		var m struct {
			Image      string
			Env        []string
			Labels     map[string]string
			Hostname   string
			HostConfig map[string]json.RawMessage
		}
		if err := json.Unmarshal(out, &m); err != nil {
			t.Fatalf("forwarded body is not JSON: %v", err)
		}
		if !fuzzRules.ImageAllowed(m.Image) {
			t.Fatalf("image %q forwarded", m.Image)
		}
		for _, e := range m.Env {
			if !envPattern.MatchString(e) {
				t.Fatalf("env %q forwarded", e)
			}
		}
		if m.Labels[naming.ManagedLabel] != naming.ManagedValue {
			t.Fatal("managed label missing")
		}
		for k := range m.Labels {
			switch k {
			case naming.ManagedLabel, naming.LabelUser, naming.LabelPolicy, naming.LabelConfig, naming.LabelStorage:
			default:
				t.Fatalf("label %q forwarded", k)
			}
		}
		allowed := map[string]bool{
			"Runtime": true, "NetworkMode": true, "Memory": true, "MemorySwap": true,
			"NanoCpus": true, "PidsLimit": true, "Privileged": true, "ReadonlyRootfs": true,
			"Mounts": true, "Dns": true, "AutoRemove": true, "RestartPolicy": true,
			"LogConfig": true, "StorageOpt": true,
		}
		for k := range m.HostConfig {
			if !allowed[k] {
				t.Fatalf("HostConfig key %q forwarded", k)
			}
		}
		var hc struct {
			Runtime     string
			NetworkMode string
			Memory      int64
			MemorySwap  int64
			NanoCpus    int64
			PidsLimit   int64
			Privileged  bool
			Mounts      []map[string]any
			Dns         []string
		}
		raw, _ := json.Marshal(m.HostConfig)
		if err := json.Unmarshal(raw, &hc); err != nil {
			t.Fatalf("HostConfig: %v", err)
		}
		if hc.Privileged || !fuzzRules.Runtimes[hc.Runtime] {
			t.Fatalf("bad runtime or privileged: %+v", hc)
		}
		if hc.NetworkMode != fuzzRules.Network && hc.NetworkMode != fuzzRules.OfflineNetwork {
			t.Fatalf("network %q forwarded", hc.NetworkMode)
		}
		if hc.Memory <= 0 || hc.Memory > fuzzRules.MaxMemory || hc.MemorySwap != hc.Memory {
			t.Fatalf("memory %d swap %d", hc.Memory, hc.MemorySwap)
		}
		if hc.NanoCpus <= 0 || hc.NanoCpus > fuzzRules.MaxNanoCPUs {
			t.Fatalf("cpus %d", hc.NanoCpus)
		}
		if hc.PidsLimit <= 0 || hc.PidsLimit > fuzzRules.MaxPids {
			t.Fatalf("pids %d", hc.PidsLimit)
		}
		for _, d := range hc.Dns {
			if d != fuzzRules.AllowedDNS || hc.NetworkMode != fuzzRules.Network {
				t.Fatalf("dns %q on %q", d, hc.NetworkMode)
			}
		}
		if naming.EphemeralName.MatchString(cname) {
			if len(hc.Mounts) != 0 {
				t.Fatalf("ephemeral container got mounts %v", hc.Mounts)
			}
			return
		}
		if len(hc.Mounts) != 1 {
			t.Fatalf("mounts %v", hc.Mounts)
		}
		mt := hc.Mounts[0]
		src, _ := mt["Source"].(string)
		if mt["Type"] != "volume" || mt["Target"] != naming.HomeDir || len(mt) != 3 ||
			!naming.VolumeName.MatchString(src) || naming.UserHash(src) != naming.UserHash(cname) {
			t.Fatalf("mount %v for container %q", mt, cname)
		}
	})
}

// FuzzValidateVolume sends hostile volume bodies. An accepted volume is a
// local, terminal-named volume whose only driver option is the proxy's quota,
// so no bind or device option can reach the daemon.
func FuzzValidateVolume(f *testing.F) {
	vol := naming.Volume("u1", "default")
	f.Add(`{"Name":"` + vol + `"}`)
	f.Add(`{"Name":"` + vol + `","Driver":"local","Labels":{"termiplus.user":"u1"}}`)
	f.Add(`{"Name":"` + vol + `","DriverOpts":{"o":"bind","device":"/"}}`)
	f.Add(`{"Name":"` + vol + `","Driver":"nfs"}`)
	f.Add(`{"Name":"/etc","Driver":"local"}`)
	f.Add(`{"Name":"` + vol + `","Labels":{"x":"y"}}`)
	f.Add(`{"Name":"` + vol + `","Name":"other"}`)
	f.Add(`{"Name":"` + vol + `"} {}`)
	f.Fuzz(func(t *testing.T, in string) {
		out, err := fuzzRules.ValidateVolume(strings.NewReader(in))
		if err != nil {
			return
		}
		var m struct {
			Name       string
			Driver     string
			Labels     map[string]string
			DriverOpts map[string]string
		}
		if err := json.Unmarshal(out, &m); err != nil {
			t.Fatalf("forwarded body is not JSON: %v", err)
		}
		if !naming.VolumeName.MatchString(m.Name) || m.Driver != "local" {
			t.Fatalf("volume %q driver %q forwarded", m.Name, m.Driver)
		}
		if len(m.DriverOpts) != 1 || m.DriverOpts["size"] != fuzzRules.HomeVolumeSize {
			t.Fatalf("driver options %v forwarded", m.DriverOpts)
		}
		if m.Labels[naming.ManagedLabel] != naming.ManagedValue {
			t.Fatal("managed label missing")
		}
		for k := range m.Labels {
			if !strings.HasPrefix(k, "termiplus.") {
				t.Fatalf("label %q forwarded", k)
			}
		}
	})
}
