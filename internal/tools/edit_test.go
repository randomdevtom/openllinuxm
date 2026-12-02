package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLooseEdit(t *testing.T) {
	d := t.TempDir()
	f := filepath.Join(d, "a.py")
	os.WriteFile(f, []byte("def f():\n    x = 1\n    return x\n"), 0o644)
	out, ok := Run(context.Background(), d, "edit_file", map[string]any{"path": "a.py", "old": "  x = 1\n  return x", "new": "  x = 2\n  return x"})
	if !ok {
		t.Fatal(out)
	}
	b, _ := os.ReadFile(f)
	if string(b) != "def f():\n    x = 2\n    return x\n" {
		t.Fatalf("got %q", b)
	}
	out, ok = Run(context.Background(), d, "edit_file", map[string]any{"path": "a.py", "old": "    return y", "new": "z"})
	if ok || !strings.Contains(out, "3:     return x") {
		t.Fatalf("want nearest lines, got %q", out)
	}
}

func TestReadWindow(t *testing.T) {
	d := t.TempDir()
	var b strings.Builder
	for i := 1; i <= 5000; i++ {
		b.WriteString("line\n")
	}
	os.WriteFile(filepath.Join(d, "big"), []byte(b.String()), 0o644)
	out, ok := Run(context.Background(), d, "read_file", map[string]any{"path": "big", "offset": float64(10), "limit": float64(3)})
	if !ok || out != "line\nline\nline\n\n[lines 10-12 of 5000]" {
		t.Fatalf("got %q", out)
	}
	out, _ = Run(context.Background(), d, "read_file", map[string]any{"path": "big"})
	if !strings.Contains(out, "file has 5000 lines") {
		t.Fatalf("no line count: %q", out[len(out)-80:])
	}
	os.WriteFile(filepath.Join(d, "bin"), []byte{1, 0, 2}, 0o644)
	if out, ok = Run(context.Background(), d, "read_file", map[string]any{"path": "bin"}); ok {
		t.Fatalf("binary read: %q", out)
	}
}
