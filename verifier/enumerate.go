package verifier

import (
	"fmt"
	"sort"
)

// EnumerationResult 是微型模型全状态穷举的结果。
type EnumerationResult struct {
	TotalCandidates int     // 位图空间中的全部赋值（含非法）
	LegalStates     []State // 屏障+撕裂预算允许的状态
	IllegalCount    int
	Reports         []*Report // 与 LegalStates 一一对应
	BadStates       []*Report // 出现过早确认的合法状态
	// CutGroups: 规范切点 k -> 该切点下所有合法状态的两恢复器共同严格集合
	CutGroups map[int][]IntSet
}

// Enumerate 穷举每个意图的全部扇区位图组合。
// maxStates 是安全上限，超过则返回错误，避免大夹具误触发指数爆炸。
func (f *Fixture) Enumerate(maxStates int) (*EnumerationResult, error) {
	total := 1
	choices := make([]int, f.N())
	for i := range f.Writes {
		choices[i] = f.FullMask(i) + 1
		total *= choices[i]
		if total > maxStates {
			return nil, fmt.Errorf("状态空间 %d 超过穷举上限 %d，请改用 bench 子命令的 cut 分析", total, maxStates)
		}
	}
	res := &EnumerationResult{
		TotalCandidates: total,
		CutGroups:       map[int][]IntSet{},
	}
	cur := make([]int, f.N())
	var rec func(i int)
	rec = func(i int) {
		if i == f.N() {
			s := State{Masks: append([]int{}, cur...)}
			if !f.Legal(s) {
				res.IllegalCount++
				return
			}
			rep := f.Recover(s)
			res.LegalStates = append(res.LegalStates, s)
			res.Reports = append(res.Reports, rep)
			if rep.Premature {
				res.BadStates = append(res.BadStates, rep)
			}
			k := f.CanonicalCut(s)
			res.CutGroups[k] = append(res.CutGroups[k], rep.JointStrict)
			return
		}
		for m := 0; m < choices[i]; m++ {
			cur[i] = m
			rec(i + 1)
		}
	}
	rec(0)
	return res, nil
}

// JointSetAtCut 汇总某规范切点下“在该切点的所有合法状态中都成立”的
// 共同严格隔离集合：即该切点各状态 JointStrict 的交集。
func JointSetAcross(sets []IntSet) IntSet {
	if len(sets) == 0 {
		return IntSet{}
	}
	out := IntSet{}
	for k := range sets[0] {
		all := true
		for _, s := range sets[1:] {
			if !s[k] {
				all = false
				break
			}
		}
		if all {
			out[k] = true
		}
	}
	return out
}

// ShortestBad 返回“最短可重放掉电状态”。
// 排序键依次为：完整落稳意图数最少、总落稳扇区数最少、位图字典序最小。
// 完整落稳越少意味着重放需要准备的写入越少，即最短。
func (f *Fixture) ShortestBad(bad []*Report) *Report {
	if len(bad) == 0 {
		return nil
	}
	cand := append([]*Report{}, bad...)
	sort.SliceStable(cand, func(a, b int) bool {
		sa, sb := cand[a].State, cand[b].State
		fa, fb := f.fullCount(sa), f.fullCount(sb)
		if fa != fb {
			return fa < fb
		}
		ba, bb := f.bitsCount(sa), f.bitsCount(sb)
		if ba != bb {
			return ba < bb
		}
		for i := range sa.Masks {
			if sa.Masks[i] != sb.Masks[i] {
				return sa.Masks[i] < sb.Masks[i]
			}
		}
		return false
	})
	return cand[0]
}

func (f *Fixture) fullCount(s State) int {
	n := 0
	for i := range s.Masks {
		if s.Masks[i] == f.FullMask(i) {
			n++
		}
	}
	return n
}

func (f *Fixture) bitsCount(s State) int {
	n := 0
	for _, m := range s.Masks {
		for m > 0 {
			m &= m - 1
			n++
		}
	}
	return n
}

// ExtraEdge 是综合出来的一条额外顺序约束及其私见反例。
type ExtraEdge struct {
	Before        int      `json:"before"`
	After         int      `json:"after"`
	WitnessStates []State  `json:"-"` // 只被该边（在当前集合内）排除的最短反例
	WitnessText   []string `json:"witnesses"`
	Reason        string   `json:"reason"`
}

// reachability 计算屏障图（含现有边与候选边）的传递闭包。
func reachability(n int, edges []Barrier) [][]bool {
	reach := make([][]bool, n)
	for i := range reach {
		reach[i] = make([]bool, n)
	}
	for _, e := range edges {
		reach[e.Before][e.After] = true
	}
	for k := 0; k < n; k++ {
		for i := 0; i < n; i++ {
			for j := 0; j < n; j++ {
				if reach[i][k] && reach[k][j] {
					reach[i][j] = true
				}
			}
		}
	}
	return reach
}

// candidateEdges 生成可消除过早确认的候选额外屏障：
// 对每条“提交/标记 落稳而引用数据未完整”的坏状态，加入
// 数据写 -> 提交、数据写 -> 标记 两类边（跳过已成环/已存在的）。
func (f *Fixture) candidateEdges() []Barrier {
	have := map[Barrier]bool{}
	for _, e := range f.Edges {
		have[e] = true
	}
	var out []Barrier
	add := func(b, a int) {
		e := Barrier{Before: b, After: a}
		if b == a || have[e] {
			return
		}
		have[e] = true
		out = append(out, e)
	}
	for _, w := range f.Writes {
		if w.Kind != "commit" {
			continue
		}
		for _, r := range w.Refs {
			wi := f.findWrite(r)
			if wi < 0 {
				continue
			}
			add(wi, w.ID) // 引用块代先于提交落稳
			for _, m := range f.Writes {
				if m.Kind == "marker" {
					add(wi, m.ID) // 引用块代先于隔离标记落稳
				}
			}
		}
		// 提交本身先于其对象的标记位（杜绝只落标记的确认）。
		for _, m := range f.Writes {
			if m.Kind == "marker" && m.Marker != nil && m.Marker.Obj == w.Obj {
				add(w.ID, m.ID)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Before != out[j].Before {
			return out[i].Before < out[j].Before
		}
		return out[i].After < out[j].After
	})
	return out
}

func (f *Fixture) findWrite(r Ref) int {
	for i, w := range f.Writes {
		if w.Kind == "write" && w.Block == r.Block && w.Gen == r.Gen {
			return i
		}
	}
	return -1
}

// withEdge 返回加入边后的临时夹具（复制，不改原夹具）。
func (f *Fixture) withEdge(edges []Barrier) *Fixture {
	g := *f
	g.Edges = append(append([]Barrier{}, f.Edges...), edges...)
	return &g
}

// SynthesizeConstraints 贪心综合一组额外屏障：
//  1. 每条候选边按“可排除的坏状态数”排序，贪心集合覆盖；
//  2. 覆盖完成后做不可冗余剪枝；
//  3. 对保留下来的每条边，单独拿掉它并重新穷举，给出私见反例，
//     证明该约束在当前集合中是必要的。
//
// 非顺序类缺陷（旧代冒充、重复标记位）无法靠加边彻底消除时，
// 通过 residual 报告：它们必须由严格恢复规则（代标签校验、标记去重）拦截。
func (f *Fixture) SynthesizeConstraints(enumMax int) (edges []ExtraEdge, residual []*Report, finalBad int, err error) {
	base, err := f.Enumerate(enumMax)
	if err != nil {
		return nil, nil, 0, err
	}
	if len(base.BadStates) == 0 {
		return nil, nil, 0, nil
	}
	badSet := map[string]bool{} // 以状态位图渲染串为键
	var badKeys []string
	keyOf := func(s State) string { return fmt.Sprint(s.Masks) }
	for _, r := range base.BadStates {
		k := keyOf(r.State)
		if !badSet[k] {
			badSet[k] = true
			badKeys = append(badKeys, k)
		}
	}

	cands := f.candidateEdges()
	// 预计算每条候选边能排除哪些坏状态。
	cover := map[Barrier]map[string]bool{}
	for _, e := range cands {
		g := f.withEdge([]Barrier{e})
		er, err := g.Enumerate(enumMax)
		if err != nil {
			return nil, nil, 0, err
		}
		still := map[string]bool{}
		for _, r := range er.BadStates {
			still[keyOf(r.State)] = true
		}
		m := map[string]bool{}
		for _, k := range badKeys {
			if !still[k] {
				m[k] = true
			}
		}
		cover[e] = m
	}

	// 贪心集合覆盖。
	remaining := map[string]bool{}
	for _, k := range badKeys {
		remaining[k] = true
	}
	var chosen []Barrier
	for len(remaining) > 0 {
		var best Barrier
		bestN := -1
		for _, e := range cands {
			n := 0
			for k := range cover[e] {
				if remaining[k] {
					n++
				}
			}
			if n > bestN {
				best, bestN = e, n
			}
		}
		if bestN <= 0 {
			break // 剩下的坏状态顺序约束无法消除
		}
		chosen = append(chosen, best)
		for k := range cover[best] {
			delete(remaining, k)
		}
	}

	// 不可冗余剪枝：若某边被其余边的覆盖包含，则丢弃。
	kept := map[Barrier]bool{}
	var irred []Barrier
	for _, e := range chosen {
		kept[e] = true
	}
	for _, e := range chosen {
		unique := false
		for k := range cover[e] {
			only := true
			for e2 := range kept {
				if e2 != e && cover[e2][k] {
					only = false
					break
				}
			}
			if only {
				unique = true
				break
			}
		}
		if unique {
			irred = append(irred, e)
		} else {
			delete(kept, e)
		}
	}

	// 最终夹具复核：统计剩余坏状态（非顺序缺陷）。
	final := f.withEdge(irred)
	fer, err := final.Enumerate(enumMax)
	if err != nil {
		return nil, nil, 0, err
	}
	residual = fer.BadStates
	finalBad = len(fer.BadStates)

	// 每条保留边单独拿掉后的私见反例。
	for _, e := range irred {
		var others []Barrier
		for _, e2 := range irred {
			if e2 != e {
				others = append(others, e2)
			}
		}
		g := f.withEdge(others)
		er, err := g.Enumerate(enumMax)
		if err != nil {
			return nil, nil, 0, err
		}
		shortest := g.ShortestBad(er.BadStates)
		ee := ExtraEdge{
			Before: e.Before,
			After:  e.After,
			Reason: f.edgeReason(e),
		}
		if shortest != nil {
			ee.WitnessStates = []State{shortest.State}
			ee.WitnessText = []string{g.FormatState(shortest.State)}
			ee.WitnessText = append(ee.WitnessText, shortest.Hazards...)
		}
		edges = append(edges, ee)
	}
	return edges, residual, finalBad, nil
}

func (f *Fixture) edgeReason(e Barrier) string {
	a, b := f.Writes[e.Before], f.Writes[e.After]
	return fmt.Sprintf("要求 %s(w%d) 完整落稳后，%s(w%d) 才允许落稳",
		label(a), e.Before, label(b), e.After)
}

func label(w Intent) string {
	if w.Name != "" {
		return w.Name
	}
	return w.Kind
}
