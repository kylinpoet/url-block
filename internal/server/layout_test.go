package server

import (
	"path/filepath"
	"testing"
)

// seatOf 取指定机器的座位（行、列）。
func seatOf(t *testing.T, r *StudentRegistry, id string) (int, int) {
	t.Helper()
	for _, s := range r.List() {
		if s.ID == id {
			return s.Row, s.Col
		}
	}
	t.Fatalf("找不到学生机 %s", id)
	return 0, 0
}

// TestLayoutAutoSeats 验证自动排位：每行 cols 台，行号列号从 1 开始。
func TestLayoutAutoSeats(t *testing.T) {
	r := NewStudentRegistry()
	for i := 0; i < 5; i++ {
		r.Touch("id-"+string(rune('a'+i)), "10.0.0.1", "机器", nil)
	}
	ids := []string{"id-a", "id-b", "id-c", "id-d", "id-e"}

	placed, unplaced := r.AutoSeats(ids, 2, 0)
	if placed != 5 || unplaced != 0 {
		t.Fatalf("应全部排位，实际 placed=%d unplaced=%d", placed, unplaced)
	}
	// 每行 2 台：a=1-1, b=1-2, c=2-1, d=2-2, e=3-1
	want := map[string][2]int{
		"id-a": {1, 1}, "id-b": {1, 2}, "id-c": {2, 1}, "id-d": {2, 2}, "id-e": {3, 1},
	}
	for id, w := range want {
		row, col := seatOf(t, r, id)
		if row != w[0] || col != w[1] {
			t.Fatalf("%s 座位应为 %d-%d，实际 %d-%d", id, w[0], w[1], row, col)
		}
	}
}

// TestLayoutAutoSeatsPerGroup 验证不同分组各自从第 1 排第 1 座开始排（互不影响）。
func TestLayoutAutoSeatsPerGroup(t *testing.T) {
	r := NewStudentRegistry()
	r.Touch("id-a", "10.0.0.1", "A", nil)
	r.Touch("id-b", "10.0.0.2", "B", nil)
	r.Touch("id-c", "10.0.0.3", "C", nil)
	r.SetGroups([]string{"id-a", "id-b"}, "机房一")
	r.SetGroups([]string{"id-c"}, "机房二")

	placed, _ := r.AutoSeats([]string{"id-a", "id-b", "id-c"}, 12, 0)
	if placed != 3 {
		t.Fatalf("应排位 3 台，实际 %d", placed)
	}
	if row, col := seatOf(t, r, "id-a"); row != 1 || col != 1 {
		t.Fatalf("id-a 座位应为 1-1，实际 %d-%d", row, col)
	}
	if row, col := seatOf(t, r, "id-b"); row != 1 || col != 2 {
		t.Fatalf("id-b 座位应为 1-2，实际 %d-%d", row, col)
	}
	// 另一个机房独立从 1-1 开始
	if row, col := seatOf(t, r, "id-c"); row != 1 || col != 1 {
		t.Fatalf("id-c 座位应为 1-1，实际 %d-%d", row, col)
	}
}

// TestLayoutAutoSeatsCapacity 验证固定行数时超出容量的机器留作"未排位"。
func TestLayoutAutoSeatsCapacity(t *testing.T) {
	r := NewStudentRegistry()
	for i := 0; i < 5; i++ {
		r.Touch("id-"+string(rune('a'+i)), "10.0.0.1", "机器", nil)
	}
	ids := []string{"id-a", "id-b", "id-c", "id-d", "id-e"}
	placed, unplaced := r.AutoSeats(ids, 2, 2) // 2 列 × 2 排 = 4 个座位
	if placed != 4 || unplaced != 1 {
		t.Fatalf("应排位 4 台、未排位 1 台，实际 placed=%d unplaced=%d", placed, unplaced)
	}
	if row, col := seatOf(t, r, "id-e"); row != 0 || col != 0 {
		t.Fatalf("超出容量的机器应未排位，实际 %d-%d", row, col)
	}
}

// TestLayoutSetSeatsUnique 验证座位在分组内唯一：抢占时原占用者被挤成未排位。
func TestLayoutSetSeatsUnique(t *testing.T) {
	r := NewStudentRegistry()
	r.Touch("id-a", "10.0.0.1", "A", nil)
	r.Touch("id-b", "10.0.0.2", "B", nil)

	if n := r.SetSeats([]string{"id-a"}, 2, 3); n != 1 {
		t.Fatalf("设置座位应返回 1，实际 %d", n)
	}
	if row, col := seatOf(t, r, "id-a"); row != 2 || col != 3 {
		t.Fatalf("id-a 座位应为 2-3，实际 %d-%d", row, col)
	}
	// id-b 抢占同一座位，id-a 应被挤成未排位
	if n := r.SetSeats([]string{"id-b"}, 2, 3); n != 1 {
		t.Fatalf("设置座位应返回 1，实际 %d", n)
	}
	if row, col := seatOf(t, r, "id-a"); row != 0 || col != 0 {
		t.Fatalf("被挤掉的机器应未排位，实际 %d-%d", row, col)
	}
	if row, col := seatOf(t, r, "id-b"); row != 2 || col != 3 {
		t.Fatalf("id-b 座位应为 2-3，实际 %d-%d", row, col)
	}
}

// TestLayoutClearSeats 验证清除座位。
func TestLayoutClearSeats(t *testing.T) {
	r := NewStudentRegistry()
	r.Touch("id-a", "10.0.0.1", "A", nil)
	r.SetSeats([]string{"id-a"}, 1, 1)
	if n := r.ClearSeats([]string{"id-a"}); n != 1 {
		t.Fatalf("清除座位应返回 1，实际 %d", n)
	}
	if row, col := seatOf(t, r, "id-a"); row != 0 || col != 0 {
		t.Fatalf("清除后应未排位，实际 %d-%d", row, col)
	}
}

// TestLayoutPersists 验证座位与布局参数会持久化，重启后保留。
func TestLayoutPersists(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "students.json")

	r := NewStudentRegistry()
	r.SetFile(file)
	r.Touch("id-a", "10.0.0.1", "A", nil)
	r.SetLayoutConfig(12, 4)
	r.SetSeats([]string{"id-a"}, 3, 5)

	r2 := NewStudentRegistry()
	r2.SetFile(file)
	cols, rows := r2.LayoutConfig()
	if cols != 12 || rows != 4 {
		t.Fatalf("布局参数应恢复为 12×4，实际 %d×%d", cols, rows)
	}
	row, col := seatOf(t, r2, "id-a")
	if row != 3 || col != 5 {
		t.Fatalf("座位应恢复为 3-5，实际 %d-%d", row, col)
	}
}
