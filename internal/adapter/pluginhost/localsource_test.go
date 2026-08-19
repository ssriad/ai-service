package pluginhost

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/airuntime/platform/internal/app/ports"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
)

func writeArtifact(t *testing.T, root, name, manifestJSON, addr string) {
	t.Helper()
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if manifestJSON != "" {
		if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(manifestJSON), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if addr != "" {
		if err := os.WriteFile(filepath.Join(dir, "addr.txt"), []byte(addr), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestNewLocalSource_RequiresRootAndTimeout(t *testing.T) {
	if _, err := NewLocalSource(LocalSourceConfig{RequestTimeout: 1}); err == nil || perr.AsError(err).Code() != "LOCALSOURCE_ROOT_REQUIRED" {
		t.Fatalf("expected root-required, got %v", err)
	}
	if _, err := NewLocalSource(LocalSourceConfig{Root: "/tmp"}); err == nil || perr.AsError(err).Code() != "LOCALSOURCE_REQUEST_TIMEOUT_REQUIRED" {
		t.Fatalf("expected timeout-required, got %v", err)
	}
}

func TestDiscover_ValidArtifactReturnsAConnectedPort(t *testing.T) {
	root := t.TempDir()
	writeArtifact(t, root, "com.example.crm",
		`{"name":"com.example.crm","display_name":"CRM","publisher":"example","version":"1.0.0","abi_version":1,"min_host_abi":1,"max_host_abi":1}`,
		"127.0.0.1:1") // grpc.NewClient does not dial eagerly, so a target need not be reachable here.
	src, err := NewLocalSource(LocalSourceConfig{Root: root, RequestTimeout: 1000000000})
	if err != nil {
		t.Fatal(err)
	}

	discovered, err := src.Discover(context.Background(), execctx.System(execctx.Config{}))
	if err != nil {
		t.Fatalf("Discover failed: %v", err)
	}
	if len(discovered) != 1 {
		t.Fatalf("expected exactly 1 artifact, got %d", len(discovered))
	}
	if discovered[0].Manifest.Name != "com.example.crm" || discovered[0].Manifest.Version != "1.0.0" {
		t.Fatalf("unexpected manifest: %+v", discovered[0].Manifest)
	}
	if discovered[0].Conn == nil {
		t.Fatal("expected a non-nil connected port")
	}
}

func TestDiscover_ManifestDeclaresNoCapabilities(t *testing.T) {
	root := t.TempDir()
	writeArtifact(t, root, "com.example.crm",
		`{"name":"com.example.crm","publisher":"example","version":"1.0.0","abi_version":1,"min_host_abi":1,"max_host_abi":1}`,
		"127.0.0.1:1")
	src, _ := NewLocalSource(LocalSourceConfig{Root: root, RequestTimeout: 1000000000})

	discovered, err := src.Discover(context.Background(), execctx.System(execctx.Config{}))
	if err != nil {
		t.Fatal(err)
	}
	if len(discovered[0].Manifest.Capabilities) != 0 {
		t.Fatal("LocalSource must never pre-declare capabilities — they come from the live Handshake echo, not the source")
	}
}

func TestDiscover_MissingManifestSkipsTheArtifact(t *testing.T) {
	root := t.TempDir()
	writeArtifact(t, root, "broken", "", "127.0.0.1:1") // no manifest.json
	src, _ := NewLocalSource(LocalSourceConfig{Root: root, RequestTimeout: 1000000000})

	discovered, err := src.Discover(context.Background(), execctx.System(execctx.Config{}))
	if err != nil {
		t.Fatalf("Discover itself must not fail for one broken artifact: %v", err)
	}
	if len(discovered) != 0 {
		t.Fatalf("expected the broken artifact to be skipped, got %d", len(discovered))
	}
}

func TestDiscover_MalformedManifestJSONSkipsTheArtifact(t *testing.T) {
	root := t.TempDir()
	writeArtifact(t, root, "broken", `{not valid json`, "127.0.0.1:1")
	src, _ := NewLocalSource(LocalSourceConfig{Root: root, RequestTimeout: 1000000000})

	discovered, err := src.Discover(context.Background(), execctx.System(execctx.Config{}))
	if err != nil {
		t.Fatal(err)
	}
	if len(discovered) != 0 {
		t.Fatal("expected a malformed manifest.json to be skipped")
	}
}

func TestDiscover_MissingAddrSkipsTheArtifact(t *testing.T) {
	root := t.TempDir()
	writeArtifact(t, root, "broken",
		`{"name":"x","publisher":"p","version":"1.0.0","abi_version":1,"min_host_abi":1,"max_host_abi":1}`, "")
	src, _ := NewLocalSource(LocalSourceConfig{Root: root, RequestTimeout: 1000000000})

	discovered, err := src.Discover(context.Background(), execctx.System(execctx.Config{}))
	if err != nil {
		t.Fatal(err)
	}
	if len(discovered) != 0 {
		t.Fatal("expected an artifact with no addr.txt to be skipped")
	}
}

func TestDiscover_OneBrokenArtifactDoesNotBlockOthers(t *testing.T) {
	root := t.TempDir()
	writeArtifact(t, root, "broken", `{not valid`, "127.0.0.1:1")
	writeArtifact(t, root, "good",
		`{"name":"com.example.good","publisher":"p","version":"1.0.0","abi_version":1,"min_host_abi":1,"max_host_abi":1}`,
		"127.0.0.1:1")
	src, _ := NewLocalSource(LocalSourceConfig{Root: root, RequestTimeout: 1000000000})

	discovered, err := src.Discover(context.Background(), execctx.System(execctx.Config{}))
	if err != nil {
		t.Fatal(err)
	}
	if len(discovered) != 1 || discovered[0].Manifest.Name != "com.example.good" {
		t.Fatalf("expected exactly the good artifact to survive, got %+v", discovered)
	}
}

func TestDiscover_UnreadableRootIsATypedFailure(t *testing.T) {
	src, _ := NewLocalSource(LocalSourceConfig{Root: filepath.Join(t.TempDir(), "does-not-exist"), RequestTimeout: 1000000000})

	_, err := src.Discover(context.Background(), execctx.System(execctx.Config{}))
	if err == nil || perr.AsError(err).Code() != "LOCALSOURCE_ROOT_UNREADABLE" {
		t.Fatalf("expected LOCALSOURCE_ROOT_UNREADABLE, got %v", err)
	}
}

func TestDiscover_NonDirectoryEntriesAreIgnored(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "stray-file.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	src, _ := NewLocalSource(LocalSourceConfig{Root: root, RequestTimeout: 1000000000})

	discovered, err := src.Discover(context.Background(), execctx.System(execctx.Config{}))
	if err != nil {
		t.Fatal(err)
	}
	if len(discovered) != 0 {
		t.Fatal("expected a stray non-directory file to be ignored, not treated as an artifact")
	}
}

// --- injected dialer ---

type fakeDialer struct {
	calls []string
	conn  ports.PluginInstancePort
	err   error
}

func (f *fakeDialer) Dial(ctx context.Context, addr string) (ports.PluginInstancePort, error) {
	f.calls = append(f.calls, addr)
	return f.conn, f.err
}

func TestNewLocalSource_InjectedDialerBypassesTimeoutRequirement(t *testing.T) {
	// A caller supplying its own Dialer configures its own timeout —
	// LocalSourceConfig.RequestTimeout is irrelevant in that path.
	if _, err := NewLocalSource(LocalSourceConfig{Root: "/tmp", Dialer: &fakeDialer{}}); err != nil {
		t.Fatalf("expected construction to succeed with an injected dialer and no RequestTimeout, got %v", err)
	}
}

func TestDiscover_UsesTheInjectedDialer(t *testing.T) {
	root := t.TempDir()
	writeArtifact(t, root, "com.example.crm",
		`{"name":"com.example.crm","publisher":"example","version":"1.0.0","abi_version":1,"min_host_abi":1,"max_host_abi":1}`,
		"plugin-instance.internal:9443")
	dialer := &fakeDialer{conn: &fakeInstanceConn{}}
	src, err := NewLocalSource(LocalSourceConfig{Root: root, Dialer: dialer})
	if err != nil {
		t.Fatal(err)
	}

	discovered, err := src.Discover(context.Background(), execctx.System(execctx.Config{}))
	if err != nil {
		t.Fatal(err)
	}
	if len(discovered) != 1 {
		t.Fatalf("expected 1 artifact, got %d", len(discovered))
	}
	if len(dialer.calls) != 1 || dialer.calls[0] != "plugin-instance.internal:9443" {
		t.Fatalf("expected the injected dialer to be called with the addr.txt target, got %v", dialer.calls)
	}
}

func TestDiscover_InjectedDialerFailureSkipsTheArtifact(t *testing.T) {
	root := t.TempDir()
	writeArtifact(t, root, "com.example.crm",
		`{"name":"com.example.crm","publisher":"example","version":"1.0.0","abi_version":1,"min_host_abi":1,"max_host_abi":1}`,
		"unreachable:9443")
	dialer := &fakeDialer{err: perr.New(perr.Unavailable, "PLUGINDIALER_DIAL_FAILED")}
	src, _ := NewLocalSource(LocalSourceConfig{Root: root, Dialer: dialer})

	discovered, err := src.Discover(context.Background(), execctx.System(execctx.Config{}))
	if err != nil {
		t.Fatal(err)
	}
	if len(discovered) != 0 {
		t.Fatal("expected a dial failure to skip the artifact, not fail the whole Discover call")
	}
}
