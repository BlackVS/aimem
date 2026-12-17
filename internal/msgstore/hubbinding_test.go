package msgstore

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"aimem/internal/privatefile"
)

func TestHubBinding(t *testing.T) {
	root, dir := t.TempDir(), t.TempDir()
	key := filepath.Join(t.TempDir(), "w1.key")
	b, path, err := SaveHubBinding(root, dir, HubBinding{Hub: "h1", Base: "https://hub.example:8443", Name: "w1", KeyFile: key, Client: "claude-code"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(path, ".hub.json") || filepath.Dir(path) != filepath.Dir(BindingPath(root, b.Checkout)) {
		t.Fatalf("the hub binding's path %s", path)
	}
	if err := privatefile.Check(path); err != nil {
		t.Fatalf("the hub binding is not private: %v", err)
	}
	got, err := FindHubBinding(root, dir)
	if err != nil || got == nil || got.Name != "w1" || got.KeyFile != key || got.Version != 1 {
		t.Fatalf("%+v %v", got, err)
	}
	// An aimem that knows only local names reads no hub binding.
	if lb, err := FindBinding(root, dir); err != nil || lb != nil {
		t.Fatalf("the local reader found %+v %v", lb, err)
	}
	// A file other accounts can read is refused, as is one of another
	// checkout or with a relative key file.
	if runtime.GOOS != "windows" {
		if err := privatefile.Expose(path); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadHubBinding(root, dir); err == nil {
			t.Fatal("a hub binding other accounts can read was used")
		}
	}
	os.Remove(path)
	if _, _, err := SaveHubBinding(root, dir, HubBinding{Hub: "h1", Base: "https://hub.example:8443", Name: "w1", KeyFile: "rel.key", Client: "claude-code"}); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadHubBinding(root, dir); err == nil || strings.Contains(err.Error(), "rel.key") {
		t.Fatalf("a relative key file: %v", err)
	}
	if p, err := RemoveHubBinding(root, dir); err != nil || p != path {
		t.Fatalf("%s %v", p, err)
	}
	if got, err := LoadHubBinding(root, dir); err != nil || got != nil {
		t.Fatalf("after removal: %+v %v", got, err)
	}
}

func TestReadHubKey(t *testing.T) {
	dir := t.TempDir()
	key := KeyPrefix + strings.Repeat("A", 43)
	write := func(content string) string {
		p := filepath.Join(dir, "k")
		os.Remove(p)
		f, err := privatefile.Create(p)
		if err != nil {
			t.Fatal(err)
		}
		f.WriteString(content)
		f.Close()
		return p
	}
	base := "https://hub.example:8443"
	if k, err := ReadHubKey(write(HubKeyHeader("w1", base)+"\n"+key+"\n"), "w1", base); err != nil || k != key {
		t.Fatalf("%q %v", k, err)
	}
	for label, content := range map[string]string{
		"another name":  HubKeyHeader("w2", base) + "\n" + key + "\n",
		"another hub":   HubKeyHeader("w1", "https://other:8443") + "\n" + key + "\n",
		"a local file":  key + "\n",
		"no key":        HubKeyHeader("w1", base) + "\n",
		"a third line":  HubKeyHeader("w1", base) + "\n" + key + "\nmore\n",
		"a bad key":     HubKeyHeader("w1", base) + "\nnot-a-key\n",
		"an empty file": "",
	} {
		_, err := ReadHubKey(write(content), "w1", base)
		if err != ErrHubKeyFile {
			t.Errorf("%s: %v", label, err)
		}
	}
	if _, err := ReadHubKey(filepath.Join(dir, "none"), "w1", base); err != ErrHubKeyFile {
		t.Fatalf("a missing file: %v", err)
	}
}
