package console

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestReadTailDropsPartialFirstLine 评审 #9 回归：从文件中部读取时丢弃残缺首行。
func TestReadTailDropsPartialFirstLine(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "access.log")
	// 构造超过 1 字节的偏移读取：写多行，然后只读末尾一小段。
	content := strings.Repeat("x", 100) + "\n" + `{"level":"info","content":"complete-line-1"}` + "\n" + `{"level":"info","content":"complete-line-2"}` + "\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := readTail(path, 60) // offset 落在第一行 xxxx 的中间
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "xxx") {
		t.Fatalf("残缺首行未被丢弃: %q", out)
	}
	if !strings.Contains(out, "complete-line-2") {
		t.Fatalf("完整行丢失: %q", out)
	}
}
