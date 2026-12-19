package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func testConfig(t *testing.T, name string) Config {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, "home")
	if err := os.Mkdir(home, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	project := filepath.Join(root, name)
	if err := os.Mkdir(project, 0700); err != nil {
		t.Fatal(err)
	}
	c := Config{SchemaVersion: 2, HostLoopback: true, Project: name, Instance: "devbox", Root: project, File: filepath.Join(project, configName), Mounts: []Mount{{Host: project, Guest: "/work/" + name, Writable: true}}, Environment: Environment{TimeoutSeconds: 60}}
	return c
}
func TestConfigStrictAndRelative(t *testing.T) {
	c := testConfig(t, "project")
	text := "schemaVersion: 2\nproject: project\nlima:\n  mounts:\n    - location: .\n      mountPoint: /work/project\n      writable: true\nenvironment:\n  resolver: ['./resolver']\n"
	if err := os.WriteFile(c.File, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := loadConfig(c.File)
	if err != nil {
		t.Fatal(err)
	}
	if got.Mounts[0].Host != c.Root || got.Environment.Resolver[0] != filepath.Join(c.Root, "resolver") || got.Instance != "devbox" {
		t.Fatal("relative resolution/defaults incorrect")
	}
	if err := os.WriteFile(c.File, []byte("unknown: true\n"+text), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadConfig(c.File); err == nil {
		t.Fatal("accepted unknown field")
	}
}
func TestConfigRejectsUnsafeMountsAndForwards(t *testing.T) {
	tests := []struct {
		name   string
		change func(*Config)
	}{
		{"home", func(c *Config) { c.Mounts[0].Host = os.Getenv("HOME") }},
		{"root", func(c *Config) { c.Mounts[0].Host = "/" }},
		{"guest-root", func(c *Config) { c.Mounts[0].Guest = "/" }},
		{"guest-traversal", func(c *Config) { c.Mounts[0].Guest = "/work/../etc" }},
		{"overlap", func(c *Config) { c.Mounts = append(c.Mounts, c.Mounts[0]) }},
		{"duplicate-listener", func(c *Config) {
			c.Forwards = []Forward{{GuestPort: 8080, HostPort: 80}, {GuestPort: 8080, HostPort: 81}}
		}},
		{"privileged", func(c *Config) { c.Forwards = []Forward{{GuestPort: 80, HostPort: 80}} }},
		{"target-injection", func(c *Config) {
			c.Forwards = []Forward{{GuestPort: 8080, TargetHost: "host;evil", HostPort: 80}}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := testConfig(t, "project")
			tt.change(&c)
			if err := c.validate(); err == nil {
				t.Fatal("accepted invalid config")
			}
		})
	}
}
func TestHomeSymlinkRejected(t *testing.T) {
	c := testConfig(t, "p")
	link := filepath.Join(c.Root, "home-link")
	if err := os.Symlink(os.Getenv("HOME"), link); err != nil {
		t.Fatal(err)
	}
	c.Mounts[0].Host = link
	if err := c.validate(); err == nil {
		t.Fatal("symlink bypassed home restriction")
	}
}
func TestYAMLHostLoopbackDefaultsAndHash(t *testing.T) {
	c := testConfig(t, "project")
	writeProject(t, c, yamlProject)
	base, err := loadConfig(c.File)
	if err != nil {
		t.Fatal(err)
	}
	for _, setting := range []string{"networkOpts: null", "networkOpts: {}", "networkOpts: {hostLoopback: null}", "networkOpts: {hostLoopback: true}", "networkOpts: {hostLoopback: false}"} {
		t.Run(setting, func(t *testing.T) {
			writeProject(t, c, yamlProject+"  "+setting+"\n")
			got, err := loadConfig(c.File)
			if err != nil {
				t.Fatal(err)
			}
			want := !strings.Contains(setting, "false")
			if got.HostLoopback != want {
				t.Fatalf("hostLoopback = %v, want %v", got.HostLoopback, want)
			}
			if (configHash(base) == configHash(got)) != want {
				t.Fatal("hash does not reflect effective hostLoopback setting")
			}
		})
	}
}

func TestInstanceHostLoopbackNativeDefault(t *testing.T) {
	for _, raw := range []string{`{}`, `{"networkOpts":null}`, `{"networkOpts":{"hostLoopback":null}}`, `{"networkOpts":{"hostLoopback":true}}`} {
		var inst Instance
		if err := json.Unmarshal([]byte(raw), &inst.Config); err != nil {
			t.Fatal(err)
		}
		if !inst.Config.NetworkOpts.hostLoopback() {
			t.Fatalf("missing/null setting did not default true: %s", raw)
		}
	}
}

func writeProject(t *testing.T, c Config, text string) {
	t.Helper()
	if err := os.WriteFile(c.File, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
}

const yamlProject = "schemaVersion: 2\nproject: project\nlima:\n  mounts:\n    - location: .\n      mountPoint: /work/project\n"

func TestYAMLDefaults(t *testing.T) {
	c := testConfig(t, "project")
	writeProject(t, c, yamlProject)
	got, err := loadConfig(c.File)
	if err != nil {
		t.Fatal(err)
	}
	if !got.HostLoopback || got.ForwardAgent || got.MountInotify || got.Mounts[0].Writable || got.backend() != Disabled || got.Environment.TimeoutSeconds != 60 {
		t.Fatalf("incorrect defaults: %+v", got)
	}
	if !got.forwardPolicy()[0].isIgnoreAll() {
		t.Fatal("disabled mode did not generate deny-all policy")
	}
	writeProject(t, c, yamlProject+"  ssh: {forwardAgent: true}\n  mountInotify: true\n")
	if got, err = loadConfig(c.File); err != nil || !got.ForwardAgent || !got.MountInotify {
		t.Fatalf("explicit settings not parsed: %+v, %v", got, err)
	}
}

func TestYAMLRejectsInvalidInputBeforeExecution(t *testing.T) {
	tests := map[string]string{
		"toml":                   "schema_version=1\nproject='project'\n",
		"schema":                 strings.Replace(yamlProject, "schemaVersion: 2", "schemaVersion: 1", 1),
		"numeric-name":           strings.Replace(yamlProject, "project: project", "project: 42", 1),
		"legacy-boolean":         yamlProject + "  ssh: {forwardAgent: yes}\n",
		"numeric-resolver":       yamlProject + "environment: {resolver: [42]}\n",
		"removed-local-empty":    yamlProject + "portForwarding: {}\n",
		"removed-local-null":     yamlProject + "portForwarding: null\n",
		"removed-reverse-null":   yamlProject + "reverseTunnels: {backend: null}\n",
		"removed-local-selector": yamlProject + "portForwarding: {backend: none}\n",
		"removed-empty-local":    yamlProject + "localTunnels: {}\n",
		"duplicate":              "project: other\n" + yamlProject,
		"documents":              yamlProject + "---\n{}\n",
		"tag":                    strings.Replace(yamlProject, "project: project", "project: !custom project", 1),
		"anchor":                 strings.Replace(yamlProject, "project: project", "project: &name project", 1),
		"unknown-native":         yamlProject + "  cpus: 4\n",
		"unknown-ssh":            yamlProject + "  ssh: {forwardX11: true}\n",
		"unknown-network":        yamlProject + "  networkOpts: {unknown: false}\n",
		"string-loopback":        yamlProject + "  networkOpts: {hostLoopback: 'false'}\n",
		"legacy-loopback":        yamlProject + "  networkOpts: {hostLoopback: no}\n",
		"numeric-loopback":       yamlProject + "  networkOpts: {hostLoopback: 0}\n",
		"containerd-enabled":     yamlProject + "  containerd: {user: true}\n",
		"containerd-disabled":    yamlProject + "  containerd: {system: false, user: false}\n",
		"containerd-empty":       yamlProject + "  containerd: {}\n",
		"containerd-null":        yamlProject + "  containerd: null\n",
		"timeout-zero":           yamlProject + "environment: {timeoutSeconds: 0}\n",
		"timeout-high":           yamlProject + "environment: {timeoutSeconds: 601}\n",
		"template":               strings.Replace(yamlProject, "location: .", "location: '{{.Dir}}'", 1),
		"socket":                 yamlProject + "  portForwards: [{guestSocket: /run/docker.sock, hostSocket: docker.sock}]\n",
		"invalid-native":         yamlProject + "  portForwards: [{guestPort: 22, hostPort: 8080}]\n",
		"legacy-reverse-ports":   yamlProject + "reverseTunnels: {forwards: [{listenPort: 1080, targetPort: 1080}]}\n",
		"legacy-listener-port":   yamlProject + "reverseTunnels: {forwards: [{listenPort: 1080, hostPort: 1080}]}\n",
		"legacy-target-port":     yamlProject + "reverseTunnels: {forwards: [{guestPort: 1080, targetPort: 1080}]}\n",
		"removed-local":          yamlProject + "localTunnels: {backend: ssh, forwards: [{listenPort: 8080, targetPort: 3000}]}\n",
		"reverse-udp":            yamlProject + "reverseTunnels: {forwards: [{guestPort: 8080, hostPort: 3000, proto: udp}]}\n",
		"reverse-range":          yamlProject + "reverseTunnels: {forwards: [{guestPortRange: [8080, 8090], hostPort: 3000}]}\n",
		"custom-socket":          yamlProject + "reverseTunnels: {forwards: [{listenSocket: socket, targetSocket: other}]}\n",
		"removed-reverse-ssh":    yamlProject + "reverseTunnels: {backend: ssh}\n",
		"reverse-none":           yamlProject + "reverseTunnels: {backend: none, forwards: [{guestPort: 1080, hostPort: 1080}]}\n",
	}
	for name, text := range tests {
		t.Run(name, func(t *testing.T) {
			c := testConfig(t, "project")
			writeProject(t, c, text)
			r := runnerFunc(func(context.Context, Command) (Result, error) {
				t.Fatal("executed command for invalid YAML")
				return Result{}, nil
			})
			_, err := runCLI(context.Background(), []string{"activate", "--yes", "--config", c.File}, r, &strings.Builder{}, &strings.Builder{})
			if err == nil {
				t.Fatal("accepted invalid config")
			}
		})
	}
}

func TestYAMLReverseForwardVariants(t *testing.T) {
	c := testConfig(t, "project")
	text := yamlProject +
		"reverseTunnels: {forwards: [{guestPort: 1080, hostPort: 80}, {guestPort: 1081, targetHost: registry.example, hostPort: 80}]}\n"
	writeProject(t, c, text)
	got, err := loadConfig(c.File)
	if err != nil {
		t.Fatal(err)
	}
	// guestPort is the listener in the VM, hostPort the target on the host.
	want := []Forward{{GuestPort: 1080, TargetHost: "127.0.0.1", HostPort: 80}, {GuestPort: 1081, TargetHost: "registry.example", HostPort: 80}}
	if !reflect.DeepEqual(got.Forwards, want) || got.Forwards[1].sshSpec() != "127.0.0.1:1081:registry.example:80" {
		t.Fatalf("incorrect reverse tunnels: %+v", got.Forwards)
	}
	if text := jsonString(want[1]); text != `{"guestPort":1081,"targetHost":"registry.example","hostPort":80}` {
		t.Fatalf("incorrect reverse wire format: %s", text)
	}
}

func TestYAMLCanonicalHashAndNull(t *testing.T) {
	c := testConfig(t, "project")
	writeProject(t, c, yamlProject)
	a, err := loadConfig(c.File)
	if err != nil {
		t.Fatal(err)
	}
	writeProject(t, c, "# comment\n"+yamlProject+"  ssh: {forwardAgent: null}\n  mountInotify: null\n")
	b, err := loadConfig(c.File)
	if err != nil {
		t.Fatal(err)
	}
	if configHash(a) != configHash(b) {
		t.Fatal("comments or native null defaults changed effective hash")
	}
}

func TestYAMLHomeExpansionAndSizeBound(t *testing.T) {
	c := testConfig(t, "project")
	homeProject := filepath.Join(os.Getenv("HOME"), "src")
	if err := os.Mkdir(homeProject, 0700); err != nil {
		t.Fatal(err)
	}
	writeProject(t, c, strings.Replace(yamlProject, "location: .", "location: ~/src", 1))
	got, err := loadConfig(c.File)
	if err != nil || got.Mounts[0].Host != homeProject {
		t.Fatalf("home expansion: %+v, %v", got, err)
	}
	writeProject(t, c, strings.Repeat("#", configLimit+1))
	if _, err := loadConfig(c.File); err == nil {
		t.Fatal("accepted oversized config")
	}
}

func TestForwardingModeInferredFromRules(t *testing.T) {
	for _, local := range []struct {
		name, yaml string
		mode       Backend
	}{
		{"omitted", "", Disabled},
		{"null", "  portForwards: null\n", Disabled},
		{"empty", "  portForwards: []\n", Disabled},
		{"native", "  portForwards: [{guestPort: 3000, hostPort: 8080, proto: tcp}]\n", Native},
	} {
		for _, reverse := range []struct {
			name, yaml string
			count      int
		}{
			{"omitted", "", 0},
			{"null", "reverseTunnels: null\n", 0},
			{"empty-object", "reverseTunnels: {}\n", 0},
			{"empty-list", "reverseTunnels: {forwards: []}\n", 0},
			{"null-list", "reverseTunnels: {forwards: null}\n", 0},
			{"ssh", "reverseTunnels: {forwards: [{guestPort: 1080, hostPort: 1080}]}\n", 1},
		} {
			t.Run(local.name+"/"+reverse.name, func(t *testing.T) {
				c := testConfig(t, "project")
				writeProject(t, c, yamlProject+local.yaml+reverse.yaml)
				got, err := loadConfig(c.File)
				if err != nil {
					t.Fatal(err)
				}
				if got.backend() != local.mode || len(got.Forwards) != reverse.count {
					t.Fatalf("incorrect inferred forwarding: %+v", got)
				}
				policy := got.forwardPolicy()
				if len(policy) != len(got.NativeForwards)+1 || !policy[len(policy)-1].isIgnoreAll() {
					t.Fatalf("missing deny-all fallback: %+v", policy)
				}
			})
		}
	}
}

func TestReverseTargetHostDefaultsAndOverrides(t *testing.T) {
	var defaultHash string
	for _, tt := range []struct {
		name, field, want string
	}{
		{"omitted", "", "127.0.0.1"},
		{"explicit-loopback", ", targetHost: 127.0.0.1", "127.0.0.1"},
		{"null", ", targetHost: null", "127.0.0.1"},
		{"empty", ", targetHost: ''", "127.0.0.1"},
		{"ipv6", ", targetHost: '::1'", "::1"},
		{"hostname", ", targetHost: registry.example", "registry.example"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := testConfig(t, "project")
			writeProject(t, c, yamlProject+"reverseTunnels: {forwards: [{guestPort: 1080, hostPort: 1080"+tt.field+"}]}\n")
			got, err := loadConfig(c.File)
			if err != nil {
				t.Fatal(err)
			}
			if len(got.Forwards) != 1 || got.Forwards[0].TargetHost != tt.want {
				t.Fatalf("incorrect reverse target: %+v", got.Forwards)
			}
			// Use common derived paths to compare effective configuration hashes.
			got.Root, got.File, got.Mounts = "", "", nil
			if tt.name == "omitted" {
				defaultHash = configHash(got)
			}
			if tt.want == "127.0.0.1" && configHash(got) != defaultHash {
				t.Fatal("explicit/default loopback changed effective configuration hash")
			}
		})
	}
}

func TestSampleConfigsForwardingPolicies(t *testing.T) {
	for _, name := range []string{"lh-dev.yml", "swc-dev.yml"} {
		t.Run(name, func(t *testing.T) {
			data, err := os.ReadFile("../" + name)
			if err != nil {
				t.Fatal(err)
			}
			var p projectFile
			if err := decodeConfig(data, &p); err != nil {
				t.Fatal(err)
			}
			c := testConfig(t, "project")
			c.NativeForwards, c.Forwards = p.Lima.PortForwards, p.ReverseTunnels.Forwards
			if err := c.validate(); err != nil {
				t.Fatal(err)
			}
			if !p.Lima.SSH.ForwardAgent {
				t.Fatal("sample disabled SSH agent forwarding")
			}
			policy := c.forwardPolicy()
			if len(policy) != len(c.NativeForwards)+1 || !policy[len(policy)-1].isIgnoreAll() {
				t.Fatalf("sample lost the catch-all ignore rule: %+v", policy)
			}
			if name == "swc-dev.yml" {
				if p.Lima.PortForwards == nil || len(c.NativeForwards) != 0 {
					t.Fatal("softwarecenter must remain reverse-only")
				}
			} else {
				covered := make(map[int]int)
				for _, rule := range c.NativeForwards {
					if rule.Static || rule.Proto != "any" || rule.HostIP != "127.0.0.1" || rule.GuestIP != "127.0.0.1" ||
						rule.HostPortRange[0] != rule.GuestPortRange[0] || rule.HostPortRange[1] != rule.GuestPortRange[1] {
						t.Fatalf("incorrect dynamic loopback mapping: %+v", rule)
					}
					for port := rule.GuestPortRange[0]; port <= rule.GuestPortRange[1]; port++ {
						covered[port]++
					}
				}
				reverse := make(map[int]bool)
				for _, rule := range c.Forwards {
					reverse[rule.GuestPort] = true
				}
				for port := 1; port <= maxPort; port++ {
					want := 0
					if port >= minUnprivilegedPort && !reverse[port] {
						want = 1
					}
					if covered[port] != want {
						t.Fatalf("guest port %d covered %d times, want %d", port, covered[port], want)
					}
				}
				if err := validateInstanceForwards(c, Instance{SSHLocalPort: 60022}); err != nil {
					t.Fatalf("range conflicts with protected SSH port: %v", err)
				}
			}
			wantReverse := 4
			if name == "swc-dev.yml" {
				wantReverse = 3
			}
			if len(c.Forwards) != wantReverse {
				t.Fatalf("sample lost reverse tunnels: %+v", c.Forwards)
			}
		})
	}
}

func TestReservedSSHPortAllowsOnlyDynamicIdentityRanges(t *testing.T) {
	for _, tt := range []struct {
		name      string
		rule      portForward
		wantError bool
	}{
		{"identity-range", portForward{GuestPortRange: []int{1024, 65535}, Proto: "any"}, false},
		{"single-port", portForward{GuestPort: 60022, HostPort: 60022, Proto: "tcp"}, true},
		{"static", portForward{GuestPort: 3000, HostPort: 60022, Proto: "tcp", Static: true}, true},
		{"remapped", portForward{GuestPortRange: []int{2000, 3000}, HostPortRange: []int{59500, 60500}, Proto: "tcp"}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := testConfig(t, "project")
			c.NativeForwards = []portForward{tt.rule}
			if err := c.validate(); err != nil {
				t.Fatal(err)
			}
			err := validateInstanceForwards(c, Instance{SSHLocalPort: 60022})
			if (err != nil) != tt.wantError {
				t.Fatalf("reserved-port validation: %v, want error %v", err, tt.wantError)
			}
		})
	}
}

func TestExampleConfigurations(t *testing.T) {
	// Isolate HOME so no test depends on the checkout's location under the real
	// user's home. Relative mount paths remain rooted in each example directory.
	t.Setenv("HOME", t.TempDir())
	for _, name := range []string{"native", "reverse", "none"} {
		t.Run(name, func(t *testing.T) {
			if _, err := loadConfig("examples/" + name + ".yaml"); err != nil {
				t.Fatal(err)
			}
		})
	}
	data, err := os.ReadFile("schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var schema map[string]any
	if err := json.Unmarshal(data, &schema); err != nil {
		t.Fatal(err)
	}
	if schema["$schema"] != "https://json-schema.org/draft/2020-12/schema" {
		t.Fatal("missing schema dialect")
	}
}

func TestBaseTemplateExplicitlyDisablesContainerd(t *testing.T) {
	data, err := os.ReadFile("../devbox-lima-template.yml")
	if err != nil {
		t.Fatal(err)
	}
	var template struct {
		Containerd map[string]bool `yaml:"containerd"`
	}
	if err := yaml.Unmarshal(data, &template); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"system", "user"} {
		enabled, present := template.Containerd[key]
		if !present || enabled {
			t.Fatalf("base template must explicitly set containerd.%s to false", key)
		}
	}
}

// Without --config the nearest .devvm.yaml above the working directory is used.
func TestConfigIsFoundInParentDirectories(t *testing.T) {
	c := testConfig(t, "project")
	writeProject(t, c, yamlProject)
	nested := filepath.Join(c.Root, "a", "b")
	if err := os.MkdirAll(nested, 0700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(nested)
	if got, err := loadConfig(""); err != nil || got.File != c.File {
		t.Fatalf("found %q, %v; want %s", got.File, err, c.File)
	}
	t.Chdir(filepath.Dir(c.Root))
	if _, err := loadConfig(""); err == nil || !strings.Contains(err.Error(), "run init") {
		t.Fatalf("missing config: %v", err)
	}
}
