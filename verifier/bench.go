package verifier

import (
	"fmt"
	"sort"
	"time"
)

// lcg 是确定性线性同余发生器，保证大样本只依赖合成编号与种子，
// 不读取任何外部随机源。
type lcg struct{ state uint64 }

func newLCG(seed uint64) *lcg { return &lcg{state: seed} }

func (g *lcg) next() uint64 {
	// Numerical Recipes 常数
	g.state = g.state*6364136223846793005 + 1442695040888963407
	return g.state
}

func (g *lcg) intn(n int) int {
	if n <= 0 {
		return 0
	}
	return int(g.next()>>33) % n
}

// GenConfig 控制大样本合成。
type GenConfig struct {
	NIntents int // 意图总数
	NBlocks  int // 数据块数
	Sectors  int // 每写扇区数
	Torn     int // 撕裂预算
	Seed     uint64
	EdgePct  int // 屏障密度（0 时取默认 8）
}

// GenFixture 按合成编号生成确定性大样本：
// 约 60% 数据写（块代轮转推进）、约 20% 提交、约 20% 标记位，
// 再按 ~15% 概率在保持无环的前提下加屏障。
func GenFixture(c GenConfig) *Fixture {
	rng := newLCG(c.Seed)
	f := &Fixture{TornBudget: c.Torn, Recoverers: []int{1, 2}}
	for b := 0; b < c.NBlocks; b++ {
		f.Blocks = append(f.Blocks, BlockSpec{Block: b, Sectors: c.Sectors})
	}
	genOf := make([]int, c.NBlocks) // 每块当前代
	pendingRefs := map[int][]Ref{}  // 每个对象待提交的引用
	id := 0
	for id < c.NIntents {
		roll := rng.intn(100)
		switch {
		case roll < 60:
			b := rng.intn(c.NBlocks)
			genOf[b]++
			f.Writes = append(f.Writes, Intent{
				ID: id, Name: fmt.Sprintf("w%03d-b%d-g%d", id, b, genOf[b]),
				Kind: "write", Block: b, Gen: genOf[b], Sectors: c.Sectors,
			})
			pendingRefs[b] = append(pendingRefs[b], Ref{Block: b, Gen: genOf[b]})
		case roll < 80:
			b := rng.intn(c.NBlocks)
			if len(pendingRefs[b]) == 0 {
				continue
			}
			refs := append([]Ref{}, pendingRefs[b]...)
			if len(refs) > 2 {
				refs = refs[len(refs)-2:]
			}
			obj := fmt.Sprintf("obj%02d", b)
			f.Writes = append(f.Writes, Intent{
				ID: id, Name: fmt.Sprintf("w%03d-commit-%s", id, obj),
				Kind: "commit", Obj: obj, Refs: refs,
			})
			pendingRefs[b] = nil
		default:
			b := rng.intn(c.NBlocks)
			if genOf[b] == 0 {
				continue
			}
			obj := fmt.Sprintf("obj%02d", b)
			vis := []int{1, 2}
			if rng.intn(4) == 0 {
				vis = []int{1 + rng.intn(2)} // 少量标记只有一个恢复器可见
			}
			// 约 1/6 的标记故意声明旧代，制造陈旧/重复标记场景。
			gen := genOf[b]
			if gen > 1 && rng.intn(6) == 0 {
				gen = genOf[b] - 1
			}
			f.Writes = append(f.Writes, Intent{
				ID: id, Name: fmt.Sprintf("w%03d-marker-%s-g%d", id, obj, gen),
				Kind:   "marker",
				Marker: &Marker{Obj: obj, Gen: gen, Block: b, VisibleTo: vis},
			})
		}
		id++
	}

	// 无环随机屏障：只允许小编号 -> 大编号，天然无环。
	pct := c.EdgePct
	if pct <= 0 {
		pct = 8
	}
	for a := 0; a < len(f.Writes); a++ {
		for b := a + 1; b < len(f.Writes); b++ {
			if rng.intn(100) < pct {
				f.Edges = append(f.Edges, Barrier{Before: a, After: b})
			}
		}
	}
	if err := f.Validate(); err != nil {
		panic("合成夹具自洽性失败: " + err.Error())
	}
	return f
}

// CutStat 是规范切点 k 的前缀统计。
type CutStat struct {
	Cut             int
	LegalPrefixes   int // 切点为 k 的合法状态数（含撕裂尾部变体）
	BadPrefixes     int // 其中出现过早确认的状态数
	JointStrict     IntSet
	AnyConfirmedObj []string
}

// AnalyzeCuts 以 cut 方式扫描全部前缀范围 [0, N]。
// 对每个切点 k：前 k 个意图完整落稳，其后意图允许 0 落稳，
// 并枚举“至多一个”撕裂尾部（受预算限制时），统计合法/过早确认前缀。
// 这是线性规模下的下采样：预算>1 时多撕裂组合不逐一展开，但每一个
// 被枚举的状态都严格经过 Legal/Recover 判定，不存在近似结果。
// 复杂度 O(N · S · 2^S)，S 为单意图扇区数，与 N 成线性关系。
func (f *Fixture) AnalyzeCuts() []CutStat {
	var stats []CutStat
	for k := 0; k <= f.N(); k++ {
		st := CutStat{Cut: k, JointStrict: IntSet{}}
		first := true
		// 基础状态：前 k 个 full，其余 0。
		base := make([]int, f.N())
		for i := 0; i < k; i++ {
			base[i] = f.FullMask(i)
		}
		f.evalCutState(base, &st, &first)
		// 撕裂尾部：在 k 之后挑一个 write 意图放非空非满位图。
		if f.TornBudget >= 1 {
			for t := k; t < f.N(); t++ {
				w := f.Writes[t]
				if w.Kind != "write" {
					continue
				}
				full := f.FullMask(t)
				for m := 1; m < full; m++ {
					s := append([]int{}, base...)
					s[t] = m
					f.evalCutState(s, &st, &first)
				}
			}
		}
		stats = append(stats, st)
	}
	return stats
}

func (f *Fixture) evalCutState(masks []int, st *CutStat, first *bool) {
	s := State{Masks: masks}
	if !f.Legal(s) {
		return
	}
	st.LegalPrefixes++
	rep := f.Recover(s)
	if rep.Premature {
		st.BadPrefixes++
	}
	objs := rep.JointStrict.Sorted()
	if *first {
		for _, o := range objs {
			st.JointStrict[o] = true
		}
		*first = false
	} else {
		st.JointStrict = intersect(st.JointStrict, rep.JointStrict)
	}
	for _, o := range objs {
		st.AnyConfirmedObj = append(st.AnyConfirmedObj, o)
	}
}

// BenchResult 是大样本实测结果。
type BenchResult struct {
	Elapsed         time.Duration
	Stats           []CutStat
	TotalLegal      int
	TotalBad        int
	BadCuts         []int
	ModifiedEdge    *Barrier
	ModifiedKind    string // remove | add
	RecheckLow      int
	RecheckHigh     int
	BeforeRecheck   []CutStat
	AfterRecheck    []CutStat
	LegalDelta      int
	BadDelta        int
	ChangedCutCount int
}

// Bench 在大样本上扫描 cut，并对一条屏障做修改前后的前缀范围重检。
// modify=nil 时自动选一条现有边删除；没有边则合成一条边加入。
func Bench(f *Fixture, modify *Barrier, kind string) (*BenchResult, error) {
	start := time.Now()
	res := &BenchResult{}
	res.Stats = f.AnalyzeCuts()
	for _, st := range res.Stats {
		res.TotalLegal += st.LegalPrefixes
		res.TotalBad += st.BadPrefixes
		if st.BadPrefixes > 0 {
			res.BadCuts = append(res.BadCuts, st.Cut)
		}
	}

	edge := modify
	if edge == nil {
		if e, ok := f.pickRemovableEdge(); ok {
			edge, kind = &e, "remove"
		} else if f.N() >= 2 {
			e := Barrier{Before: 0, After: f.N() - 1}
			edge, kind = &e, "add"
		}
	}
	res.ModifiedEdge, res.ModifiedKind = edge, kind
	if edge == nil {
		res.Elapsed = time.Since(start)
		return res, nil
	}

	// 受影响的 cut 范围：屏障两端点之间的全部切点。
	lo, hi := edge.Before, edge.After
	if lo > hi {
		lo, hi = hi, lo
	}
	res.RecheckLow, res.RecheckHigh = lo, hi
	g := *f
	switch kind {
	case "remove":
		g.Edges = filterEdge(f.Edges, *edge)
	case "add":
		g.Edges = append(append([]Barrier{}, f.Edges...), *edge)
	default:
		return nil, fmt.Errorf("未知屏障修改类型 %q", kind)
	}
	allAfter := g.AnalyzeCuts()
	for k := lo; k <= hi; k++ {
		res.BeforeRecheck = append(res.BeforeRecheck, res.Stats[k])
		res.AfterRecheck = append(res.AfterRecheck, allAfter[k])
		res.LegalDelta += allAfter[k].LegalPrefixes - res.Stats[k].LegalPrefixes
		res.BadDelta += allAfter[k].BadPrefixes - res.Stats[k].BadPrefixes
		if !sameCut(res.Stats[k], allAfter[k]) {
			res.ChangedCutCount++
		}
	}
	res.Elapsed = time.Since(start)
	return res, nil
}

// pickRemovableEdge 选择一条“删除后真正改变合法前缀空间”的屏障。
//
// 选边优先级（全部确定性，保证不同运行结论一致）：
//  1. 终点是数据写且入度为 1：cut 撕裂尾部枚举一定能观察到删除效果；
//  2. 终点是数据写：删除后至少存在撕裂状态的合法性翻转；
//  3. 传递闭包中无替代路径的任意边（a 到 b 不经中间节点 c 可达）。
//
// 找不到时返回 ok=false，调用方退化为“加边”演示。
func (f *Fixture) pickRemovableEdge() (Barrier, bool) {
	reach := reachability(f.N(), f.Edges)
	indeg := make([]int, f.N())
	for _, e := range f.Edges {
		indeg[e.After]++
	}
	nonRedundant := func(e Barrier) bool {
		for c := 0; c < f.N(); c++ {
			if c == e.Before || c == e.After {
				continue
			}
			if reach[e.Before][c] && reach[c][e.After] {
				return false
			}
		}
		return true
	}
	score := func(e Barrier) int {
		switch {
		case f.Writes[e.After].Kind == "write" && indeg[e.After] == 1 && nonRedundant(e):
			return 3
		case f.Writes[e.After].Kind == "write" && nonRedundant(e):
			return 2
		case nonRedundant(e):
			return 1
		default:
			return 0
		}
	}
	best, bestScore := Barrier{}, 0
	for _, e := range f.Edges {
		s := score(e)
		if s > bestScore || (s == bestScore && s > 0 && lessEdge(e, best)) {
			best, bestScore = e, s
		}
	}
	return best, bestScore > 0
}

// lessEdge 提供稳定的并列次序：跨度大的优先，再按端点编号。
func lessEdge(a, b Barrier) bool {
	da, db := a.After-a.Before, b.After-b.Before
	if da != db {
		return da > db
	}
	if a.Before != b.Before {
		return a.Before < b.Before
	}
	return a.After < b.After
}

func filterEdge(edges []Barrier, target Barrier) []Barrier {
	out := edges[:0:0]
	for _, e := range edges {
		if e != target {
			out = append(out, e)
		}
	}
	return out
}

func sameCut(a, b CutStat) bool {
	if a.LegalPrefixes != b.LegalPrefixes || a.BadPrefixes != b.BadPrefixes {
		return false
	}
	ao, bo := a.JointStrict.Sorted(), b.JointStrict.Sorted()
	return fmt.Sprint(ao) == fmt.Sprint(bo)
}

// SortedBadCuts 便于稳定输出。
func SortedBadCuts(cuts []int) []int {
	out := append([]int{}, cuts...)
	sort.Ints(out)
	return out
}
