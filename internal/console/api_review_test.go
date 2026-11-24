package console

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestReadTailDropsPartialFirstLine 评审 #9 回归：从文件中部读取时丢弃残缺首行。
// 窗口经过计算，确保 offset 落在首行 xxx... 的中间——本测试在未修复基线上必须失败。
func TestReadTailDropsPartialFirstLine(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "access.log")
	line1 := `{"level":"info","content":"complete-line-1"}`
	line2 := `{"level":"info","content":"complete-line-2"}`
	content := strings.Repeat("x", 100) + "\n" + line1 + "\n" + line2 + "\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	// offset = len(content) - n = 50：正好落在 100 个 x 的首行中部。
	n := int64(len(content) - 50)
	out, err := readTail(path, n)
	if err != nil {
		t.Fatal(err)
	}
	want := line1 + "\n" + line2 + "\n"
	if out != want {
		t.Fatalf("readTail = %q, want %q（残缺首行应被丢弃，完整行保留）", out, want)
	}
}

// TestReadTailKeepsLineWhenOffsetAtLineStart 评审 #3：offset 恰好在行首时不得误删完整首行。
func TestReadTailKeepsLineWhenOffsetAtLineStart(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "access.log")
	content := "first\nsecond\nthird\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	n := int64(len("second\nthird\n")) // offset 恰好是 "second" 的行首
	out, err := readTail(path, n)
	if err != nil {
		t.Fatal(err)
	}
	if out != "second\nthird\n" {
		t.Fatalf("readTail = %q, want %q（行首对齐时完整首行必须保留）", out, "second\nthird\n")
	}
}
