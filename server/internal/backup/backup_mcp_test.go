package backup

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCopyTreeExcludesRootShellDirectoryOnly(t *testing.T) {
	root := t.TempDir()
	staging := t.TempDir()
	write := func(rel, content string) {
		t.Helper()
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("xhan_helper.db", "db")
	write("shell/commands.json", `{"version":1,"commands":[]}`)
	write("shell/commands.json.bak", `{}`)
	write("sub/shell/keep.txt", "nested-shell-should-stay")
	write("shell-note.txt", "root file with shell prefix should stay")
	if err := copyTree(root, staging); err != nil {
		t.Fatalf("copyTree: %v", err)
	}
	for _, rel := range []string{"shell", "shell/commands.json", "shell/commands.json.bak"} {
		if _, err := os.Stat(filepath.Join(staging, filepath.FromSlash(rel))); err == nil {
			t.Errorf("归档不应包含 %s", rel)
		}
	}
	for rel, want := range map[string]string{
		"sub/shell/keep.txt": "nested-shell-should-stay",
		"shell-note.txt":     "root file with shell prefix should stay",
	} {
		got, err := os.ReadFile(filepath.Join(staging, filepath.FromSlash(rel)))
		if err != nil {
			t.Errorf("归档应包含 %s: %v", rel, err)
			continue
		}
		if string(got) != want {
			t.Errorf("%s = %q, want %q", rel, got, want)
		}
	}
}

func TestCopyTreeExcludesRootMCPDirectoryOnly(t *testing.T) {
	root := t.TempDir()
	staging := t.TempDir()

	write := func(rel, content string) {
		t.Helper()
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("xhan_helper.db", "db")
	write("mcp/servers.json", `{"version":1,"servers":[]}`)
	write("mcp/cache/alpha.json", `{"version":1}`)
	write("mcp/cache/nested/more.json", `{}`)
	write("images/a.png", "img")
	write("sub/mcp/keep.txt", "nested-mcp-should-stay")
	write("mcp-note.txt", "root file with mcp prefix should stay")
	write("history.json", "[]")

	if err := copyTree(root, staging); err != nil {
		t.Fatalf("copyTree: %v", err)
	}
	mustNotExist := []string{"mcp", "mcp/servers.json", "mcp/cache/alpha.json", "xhan_helper.db"}
	for _, rel := range mustNotExist {
		if _, err := os.Stat(filepath.Join(staging, filepath.FromSlash(rel))); err == nil {
			t.Errorf("归档不应包含 %s", rel)
		}
	}
	mustExist := map[string]string{
		"images/a.png":     "img",
		"sub/mcp/keep.txt": "nested-mcp-should-stay",
		"mcp-note.txt":     "root file with mcp prefix should stay",
		"history.json":     "[]",
	}
	for rel, want := range mustExist {
		got, err := os.ReadFile(filepath.Join(staging, filepath.FromSlash(rel)))
		if err != nil {
			t.Errorf("归档应包含 %s: %v", rel, err)
			continue
		}
		if string(got) != want {
			t.Errorf("%s 内容 = %q, want %q", rel, string(got), want)
		}
	}
}
