package verifier

import (
	"testing"
)

func tinyFixture(t *testing.T) *Fixture {
	t.Helper()
	f, err := Load("testdata/tiny.json")
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// 屏障合法性：marker(w3) 落稳要求 pointer(w2) 完整落稳。
func TestBarrierRejectsOutOfOrderDurability(t *testing.T) {
	f := tinyFixture(t)
	// w3 落稳但 w2 未落稳，违反 2->3。
	if f.Legal(EnsureState(0, 0, 0, 1, 0)) {
		t.Fatal("屏障 2->3 被违反时状态不应合法")
	}
	// w3 半落不可能（marker 只有单位图），验证正常合法状态。
	if !f.Legal(EnsureState(3, 3, 1, 1, 0)) {
		t.Fatal("全部完整落稳应当合法")
	}
}

// 撕裂预算：预算为 1 时只允许一个半落数据写。
func TestTornBudget(t *testing.T) {
	f := tinyFixture(t)
	oneTorn := EnsureState(1, 1, 0, 0, 0) // 两个 write 都半落
	if f.Legal(oneTorn) {
		t.Fatal("两个半落意图超出撕裂预算 1，不应合法")
	}
	ok := EnsureState(0, 1, 0, 0, 0) // 仅 w1 半落
	if !f.Legal(ok) {
		t.Fatal("单个半落意图在预算内，应合法")
	}
}

// 只落引用：提交落稳但 gen2 不完整 -> naive 确认、strict 拒绝。
func TestRefOnlyCommitIsPremature(t *testing.T) {
	f := tinyFixture(t)
	// w0 完整(gen1)，w1 缺失(gen2)，pointer 落稳，marker 落稳（屏障满足要求 w2 full）。
	s := EnsureState(3, 0, 1, 1, 0)
	if !f.Legal(s) {
		t.Fatal("该状态应合法")
	}
	rep := f.Recover(s)
	if !rep.RefOnlyCommit {
		t.Fatal("应当检测到只落引用")
	}
	if !rep.JointNaive["obj0"] {
		t.Fatal("naive 恢复器会过早确认 obj0")
	}
	if rep.JointStrict["obj0"] {
		t.Fatal("严格恢复器不得确认引用未完整的提交")
	}
	if !rep.Premature {
		t.Fatal("应标记为过早确认")
	}
}

// 部分扇区旧代：gen2 只落一个扇区，不能冒充 gen2 完整内容。
func TestPartialSectorOldGenerationCannotImpersonate(t *testing.T) {
	f := tinyFixture(t)
	// w0 完整 gen1；w1 半落 gen2（位图 01）；无提交/标记。
	s := EnsureState(3, 1, 0, 0, 0)
	if !f.Legal(s) {
		t.Fatal("半落状态应在撕裂预算内合法")
	}
	rep := f.Recover(s)
	if !rep.OldGenSpoof {
		t.Fatal("应标记存在旧代/半代扇区冒充风险")
	}
	if rep.Views[1].CompleteGens[Ref{Block: 0, Gen: 2}] {
		t.Fatal("gen2 扇区不全，不得视为完整代")
	}
	if !rep.Views[1].CompleteGens[Ref{Block: 0, Gen: 1}] {
		t.Fatal("gen1 仍应是可读的完整上一代")
	}
}

// 标记位重复：同对象 gen1 与 gen2 标记同时可见时 strict 拒绝。
func TestDuplicateMarkerRejected(t *testing.T) {
	f := tinyFixture(t)
	s := EnsureState(3, 3, 1, 1, 1) // 两代完整、两个标记都落稳
	if !f.Legal(s) {
		t.Fatal("状态应合法")
	}
	rep := f.Recover(s)
	if !rep.DuplicateMarker {
		t.Fatal("应检测到重复标记位")
	}
	if rep.JointStrict["obj0"] {
		t.Fatal("重复标记下严格恢复器不得确认隔离")
	}
}

// 完整健康路径：gen2 完整 + 提交 + 单一匹配标记 -> 共同严格确认。
func TestHealthyPathConfirmed(t *testing.T) {
	f := tinyFixture(t)
	s := EnsureState(3, 3, 1, 1, 0)
	rep := f.Recover(s)
	if !rep.JointStrict["obj0"] {
		t.Fatal("完整路径下两恢复器应共同严格确认 obj0")
	}
	if rep.Premature {
		t.Fatal("完整路径不应有过早确认")
	}
}

// 穷举：存在坏状态，且最短坏状态可重放；综合出的约束逐条带反例。
func TestEnumerationAndSynthesis(t *testing.T) {
	f := tinyFixture(t)
	enum, err := f.Enumerate(2_000_000)
	if err != nil {
		t.Fatal(err)
	}
	if len(enum.BadStates) == 0 {
		t.Fatal("微型夹具应当能穷举出过早确认状态")
	}
	shortest := f.ShortestBad(enum.BadStates)
	if shortest == nil || !shortest.Premature {
		t.Fatal("最短坏状态缺失")
	}
	edges, residual, finalBad, err := f.SynthesizeConstraints(2_000_000)
	if err != nil {
		t.Fatal(err)
	}
	if len(edges) == 0 {
		t.Fatal("应综合出至少一条额外顺序约束")
	}
	for _, e := range edges {
		if len(e.WitnessText) == 0 {
			t.Fatalf("约束 w%d->w%d 缺少单独拿掉时的反例", e.Before, e.After)
		}
	}
	if finalBad < len(enum.BadStates) {
		t.Logf("加约束后坏状态 %d -> %d，残余 %d 个由严格规则拦截",
			len(enum.BadStates), finalBad, len(residual))
	}
}

// 大样本 cut 分析与改屏障重检：范围必须夹在屏障两端点之间。
func TestBenchRecheckRange(t *testing.T) {
	f := GenFixture(GenConfig{NIntents: 80, NBlocks: 6, Sectors: 3, Torn: 1, Seed: 7})
	res, err := Bench(f, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Stats) != f.N()+1 {
		t.Fatalf("cut 数=%d，期望 %d", len(res.Stats), f.N()+1)
	}
	if res.ModifiedEdge == nil {
		t.Fatal("合成夹具应包含可修改的屏障")
	}
	if res.RecheckLow != res.ModifiedEdge.Before || res.RecheckHigh != res.ModifiedEdge.After {
		t.Fatalf("重检范围 [%d,%d] 与屏障端点 %v 不符",
			res.RecheckLow, res.RecheckHigh, res.ModifiedEdge)
	}
	if res.RecheckHigh < res.RecheckLow {
		t.Fatal("重检范围端点倒置")
	}
	if res.ModifiedKind == "remove" && f.Writes[res.ModifiedEdge.After].Kind == "write" {
		// 终点是数据写的非冗余边：删边后撕裂尾部合法性必然翻转，
		// cut 重检必须观察到合法前缀空间扩大。
		if res.LegalDelta <= 0 || res.ChangedCutCount == 0 {
			t.Fatalf("删除数据写入边应扩大合法前缀空间，LegalDelta=%d changed=%d",
				res.LegalDelta, res.ChangedCutCount)
		}
	}
}

// pickRemovableEdge 选出的边在删除前后必须存在精确的合法性翻转。
func TestPickedEdgeIsNonRedundant(t *testing.T) {
	f := GenFixture(GenConfig{NIntents: 100, NBlocks: 8, Sectors: 3, Torn: 1, Seed: 11})
	e, ok := f.pickRemovableEdge()
	if !ok {
		t.Skip("该随机样本没有可删除的非冗余边")
	}
	g := *f
	g.Edges = filterEdge(f.Edges, e)
	after := reachability(g.N(), g.Edges)
	// 构造精确反例：在“删除 e 之后”的图上取 e.After 的全部传递前驱并完整落稳，
	// 其余意图（含 e.Before）不落稳。删除后该集合对屏障封闭故合法；
	// 删除前因 e 无替代路径，e.Before 不在集合中，屏障被违反故非法。
	masks := make([]int, f.N())
	masks[e.After] = f.FullMask(e.After)
	for i := 0; i < f.N(); i++ {
		if after[i][e.After] {
			masks[i] = f.FullMask(i)
		}
	}
	if masks[e.Before] != 0 {
		t.Fatalf("内部错误：非冗余边 w%d->w%d 仍存在替代路径", e.Before, e.After)
	}
	if f.Legal(EnsureState(masks...)) {
		t.Fatalf("前置条件错误：该状态本应被屏障 w%d->w%d 拒绝", e.Before, e.After)
	}
	if !g.Legal(EnsureState(masks...)) {
		t.Fatal("删除非冗余边后该状态应变为合法")
	}
}
