package verifier

import "testing"

// 适配仓库根目录随附的最小合成输入。
func TestLoadPublishedFixture(t *testing.T) {
	f, err := LoadPublished("../fixture.json")
	if err != nil {
		t.Fatal(err)
	}
	if f.N() != 4 {
		t.Fatalf("意图数=%d，期望 4", f.N())
	}
	if len(f.Edges) != 1 || f.Edges[0] != (Barrier{Before: 2, After: 3}) {
		t.Fatalf("屏障映射错误: %v", f.Edges)
	}
	if f.TornBudget != 1 {
		t.Fatalf("撕裂预算=%d，期望 1", f.TornBudget)
	}
	// payload0/payload1 必须是块 0 的 gen1/gen2 数据写。
	if f.Writes[0].Kind != "write" || f.Writes[0].Gen != 1 ||
		f.Writes[1].Kind != "write" || f.Writes[1].Gen != 2 {
		t.Fatalf("数据写代映射错误: %+v %+v", f.Writes[0], f.Writes[1])
	}
	if f.Writes[2].Kind != "commit" || f.Writes[3].Kind != "marker" {
		t.Fatalf("类型推断错误: %q %q", f.Writes[2].Kind, f.Writes[3].Kind)
	}
	enum, err := f.Enumerate(2_000_000)
	if err != nil {
		t.Fatal(err)
	}
	if len(enum.LegalStates) == 0 {
		t.Fatal("最小夹具应至少存在合法前缀")
	}
}
