package server

import (
	"path/filepath"
	"testing"
)

// TestLayoutAutoSeatsByIP 验证按 IP 地址排位：同机房内按 IP 数值升序入座。
func TestLayoutAutoSeatsByIP(t *testing.T) {
	r := NewStudentRegistry()
	r.Touch("id-c", "10.0.0.30", "C", nil)
	r.Touch("id-a", "10.0.0.9", "A", nil)
	r.Touch("id-b", "10.0.0.100", "B", nil)

	placed, unplaced := r.AutoSeatsSorted([]string{"id-c", "id-a", "id-b"}, 3, 0, SeatSortIP)
	if placed != 3 || unplaced != 0 {
		t.Fatalf("应全部排位，实际 placed=%d unplaced=%d", placed, unplaced)
	}
	// IP 数值序：9 < 30 < 100
	want := map[string][2]int{
		"id-a": {1, 1}, "id-c": {1, 2}, "id-b": {1, 3},
	}
	for id, w := range want {
		row, col := seatOf(t, r, id)
		if row != w[0] || col != w[1] {
			t.Fatalf("%s 座位应为 %d-%d，实际 %d-%d", id, w[0], w[1], row, col)
		}
	}
}

// TestLayoutAutoSeatsByIPPerGroup 验证按 IP 排位时各机房独立从 1-1 开始。
func TestLayoutAutoSeatsByIPPerGroup(t *testing.T) {
	r := NewStudentRegistry()
	r.Touch("id-a", "10.0.2.5", "A", nil)
	r.Touch("id-b", "10.0.1.7", "B", nil)
	r.SetGroups([]string{"id-a"}, "机房一")
	r.SetGroups([]string{"id-b"}, "机房二")

	r.AutoSeatsSorted([]string{"id-a", "id-b"}, 12, 0, SeatSortIP)
	if row, col := seatOf(t, r, "id-a"); row != 1 || col != 1 {
		t.Fatalf("id-a 座位应为 1-1，实际 %d-%d", row, col)
	}
	if row, col := seatOf(t, r, "id-b"); row != 1 || col != 1 {
		t.Fatalf("id-b 座位应为 1-1，实际 %d-%d", row, col)
	}
}

// TestLayoutMoveSeatSwap 验证拖放到已占用的座位时为交换位置。
func TestLayoutMoveSeatSwap(t *testing.T) {
	r := NewStudentRegistry()
	r.Touch("id-a", "10.0.0.1", "A", nil)
	r.Touch("id-b", "10.0.0.2", "B", nil)
	r.SetSeats([]string{"id-a"}, 1, 1)
	r.SetSeats([]string{"id-b"}, 1, 2)

	if !r.MoveSeat("id-a", 1, 2) {
		t.Fatal("移动座位应成功")
	}
	if row, col := seatOf(t, r, "id-a"); row != 1 || col != 2 {
		t.Fatalf("id-a 座位应为 1-2，实际 %d-%d", row, col)
	}
	if row, col := seatOf(t, r, "id-b"); row != 1 || col != 1 {
		t.Fatalf("id-b 座位应交换到 1-1，实际 %d-%d", row, col)
	}
}

// TestLayoutMoveSeatToEmpty 验证拖到空座位时为移动（原座位腾空）。
func TestLayoutMoveSeatToEmpty(t *testing.T) {
	r := NewStudentRegistry()
	r.Touch("id-a", "10.0.0.1", "A", nil)
	r.SetSeats([]string{"id-a"}, 1, 1)

	if !r.MoveSeat("id-a", 2, 5) {
		t.Fatal("移动座位应成功")
	}
	if row, col := seatOf(t, r, "id-a"); row != 2 || col != 5 {
		t.Fatalf("id-a 座位应为 2-5，实际 %d-%d", row, col)
	}
}

// TestLayoutMoveSeatNotExist 验证移动不存在的机器返回 false。
func TestLayoutMoveSeatNotExist(t *testing.T) {
	r := NewStudentRegistry()
	if r.MoveSeat("no-such-id", 1, 1) {
		t.Fatal("移动不存在的机器应返回 false")
	}
}

// TestLayoutRoomConfigIndependent 验证各机房的布局参数互相独立。
func TestLayoutRoomConfigIndependent(t *testing.T) {
	r := NewStudentRegistry()
	r.SetLayoutConfig(12, 0)   // 默认：每行 12 台
	r.SetLayoutConfigFor("机房一", 8, 5) // 机房一：8 列 5 排
	r.SetLayoutConfigFor("机房二", 20, 2)

	if c, rw := r.LayoutConfigFor("机房一"); c != 8 || rw != 5 {
		t.Fatalf("机房一布局应为 8×5，实际 %d×%d", c, rw)
	}
	if c, rw := r.LayoutConfigFor("机房二"); c != 20 || rw != 2 {
		t.Fatalf("机房二布局应为 20×2，实际 %d×%d", c, rw)
	}
	// 未单独设置的机房用默认值
	if c, rw := r.LayoutConfigFor("机房三"); c != 12 || rw != 0 {
		t.Fatalf("未设置的机房应使用默认 12×0，实际 %d×%d", c, rw)
	}
}

// TestLayoutRoomConfigPersists 验证各机房布局参数持久化。
func TestLayoutRoomConfigPersists(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "students.json")

	r := NewStudentRegistry()
	r.SetFile(file)
	r.SetLayoutConfigFor("机房一", 6, 3)

	r2 := NewStudentRegistry()
	r2.SetFile(file)
	if c, rw := r2.LayoutConfigFor("机房一"); c != 6 || rw != 3 {
		t.Fatalf("机房一布局应恢复为 6×3，实际 %d×%d", c, rw)
	}
	if c, _ := r2.LayoutConfigFor(""); c != DefaultLayoutCols {
		t.Fatalf("默认每行台数应为 %d，实际 %d", DefaultLayoutCols, c)
	}
}

// TestLayoutRenameGroupKeepsRoomConfig 验证机房改名后其布局参数一并迁移。
func TestLayoutRenameGroupKeepsRoomConfig(t *testing.T) {
	r := NewStudentRegistry()
	r.AddGroup("旧机房")
	r.SetLayoutConfigFor("旧机房", 9, 2)
	if !r.RenameGroup("旧机房", "新机房") {
		t.Fatal("重命名分组应成功")
	}
	if c, rw := r.LayoutConfigFor("新机房"); c != 9 || rw != 2 {
		t.Fatalf("新机房布局应为 9×2，实际 %d×%d", c, rw)
	}
	if _, ok := r.RoomLayouts()["旧机房"]; ok {
		t.Fatal("旧机房名下的布局参数应被迁移走")
	}
}

// TestCompareIP 验证 IP 数值比较。
func TestCompareIP(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"10.0.0.9", "10.0.0.100", -1},
		{"10.0.0.100", "10.0.0.9", 1},
		{"192.168.1.10", "192.168.1.10", 0},
		{"10.0.0.2", "10.0.1.1", -1},
	}
	for _, c := range cases {
		got := compareIP(c.a, c.b)
		if (got < 0) != (c.want < 0) || (got > 0) != (c.want > 0) {
			t.Fatalf("compareIP(%q,%q) = %d，期望 %d", c.a, c.b, got, c.want)
		}
	}
}
