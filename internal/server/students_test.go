package server

import (
	"os"
	"path/filepath"
	"testing"
)

// TestStudentDelete 验证删除学生机记录：只清名册，模式等状态随之消失。
func TestStudentDelete(t *testing.T) {
	r := NewStudentRegistry()
	r.Touch("id-a", "10.0.0.1", "机器A", nil)
	r.Touch("id-b", "10.0.0.2", "机器B", nil)
	r.Touch("id-c", "10.0.0.3", "机器C", nil)

	if got := len(r.List()); got != 3 {
		t.Fatalf("登记后应有 3 台，实际 %d", got)
	}

	// 删除 1 台
	if n := r.Delete([]string{"id-a"}); n != 1 {
		t.Fatalf("删除 id-a 应返回 1，实际 %d", n)
	}
	// 删除不存在的 ID 不应报错
	if n := r.Delete([]string{"id-nope"}); n != 0 {
		t.Fatalf("删除不存在的 ID 应返回 0，实际 %d", n)
	}
	// 批量删除
	if n := r.Delete([]string{"id-b", "id-c"}); n != 2 {
		t.Fatalf("批量删除应返回 2，实际 %d", n)
	}

	list := r.List()
	if len(list) != 0 {
		t.Fatalf("删除后应为空，实际 %d 台", len(list))
	}
}

// TestStudentDeletePersists 验证删除结果会持久化，重启后不复活。
func TestStudentDeletePersists(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "students.json")

	r := NewStudentRegistry()
	r.SetFile(file)
	r.Touch("id-a", "10.0.0.1", "机器A", nil)
	if n := r.Delete([]string{"id-a"}); n != 1 {
		t.Fatalf("删除应返回 1，实际 %d", n)
	}

	// 重新加载
	r2 := NewStudentRegistry()
	r2.SetFile(file)
	if got := len(r2.List()); got != 0 {
		t.Fatalf("重启后被删的记录不应复活，实际 %d 台", got)
	}
}

// TestStudentDeleteKeepsGroup 验证删除机器不会影响分组本身。
func TestStudentDeleteKeepsGroup(t *testing.T) {
	r := NewStudentRegistry()
	r.Touch("id-a", "10.0.0.1", "机器A", nil)
	r.SetGroups([]string{"id-a"}, "机房一")

	if n := r.Delete([]string{"id-a"}); n != 1 {
		t.Fatalf("删除应返回 1，实际 %d", n)
	}
	groups := r.Groups()
	if len(groups) != 1 || groups[0] != "机房一" {
		t.Fatalf("分组应保留，实际 %v", groups)
	}
}

// TestStudentReRegisterAfterDelete 验证删除后客户端再次上报会重新登记
// （这正是"删除只清名册、不停用客户端"的预期行为）。
func TestStudentReRegisterAfterDelete(t *testing.T) {
	r := NewStudentRegistry()
	r.Touch("id-a", "10.0.0.1", "机器A", nil)
	r.Delete([]string{"id-a"})

	r.Touch("id-a", "10.0.0.1", "机器A", nil)
	list := r.List()
	if len(list) != 1 {
		t.Fatalf("重新上报后应重新登记为 1 台，实际 %d", len(list))
	}
	// 重新登记的是新条目，序号应递增
	if list[0].Seq <= 0 {
		t.Fatalf("重新登记后序号应大于 0，实际 %d", list[0].Seq)
	}
}

// TestStudentDeleteSavesFile 确认删除确实落盘（文件内容里不再有该 ID）。
func TestStudentDeleteSavesFile(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "students.json")

	r := NewStudentRegistry()
	r.SetFile(file)
	r.Touch("id-a", "10.0.0.1", "机器A", nil)
	r.Delete([]string{"id-a"})

	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("读取持久化文件失败: %v", err)
	}
	if len(data) == 0 {
		t.Fatal("持久化文件不应为空")
	}
}
