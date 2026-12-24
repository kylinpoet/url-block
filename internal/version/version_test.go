package version

import "testing"

func TestParseClientStamp(t *testing.T) {
	cases := []struct {
		name string
		data string
		want string
	}{
		{"正常标记", "\x00urlblock-client-version=2026.12.23.1459\x00后面的内容", "2026.12.23.1459"},
		{"在末尾", "xxurlblock-client-version=2026.12.23.1459", "2026.12.23.1459"},
		{"先出现 dev 默认值再出现注入值", "abc urlblock-client-version=dev\x00xxxx urlblock-client-version=2026.12.23.1600\x00", "2026.12.23.1600"},
		{"dev 紧跟其它字母（真实二进制中的 uninitialized）", "urlblock-client-version=devuninitialized Huffman x urlblock-client-version=2026.12.23.1538\x00", "2026.12.23.1538"},
		{"dev 不算", "urlblock-client-version=dev\x00", ""},
		{"空版本", "urlblock-client-version=\x00", ""},
		{"没有标记", "random bytes 2026.12.23.1459", ""},
		{"空数据", "", ""},
	}
	for _, c := range cases {
		if got := ParseClientStamp([]byte(c.data)); got != c.want {
			t.Errorf("%s: ParseClientStamp=%q want %q", c.name, got, c.want)
		}
	}
}

func TestCompare(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"2026.12.23.1459", "2026.12.23.1459", 0},
		{"2026.12.23.1500", "2026.12.23.1459", 1},
		{"2026.12.23.1459", "2026.12.23.1500", -1},
		{"dev", "2026.12.23.1459", -1},
		{"2026.12.23.1459", "dev", 1},
		{"2026.12.24.0001", "2026.12.23.2359", 1},
	}
	for _, c := range cases {
		if got := Compare(c.a, c.b); got != c.want {
			t.Errorf("Compare(%q,%q)=%d want %d", c.a, c.b, got, c.want)
		}
	}
}
