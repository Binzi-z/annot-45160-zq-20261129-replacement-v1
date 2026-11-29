// Package verifier 实现只读断电复核的合成模型。
//
// 模型对象全部由 JSON 中的合成编号描述，不读取任何磁盘镜像：
//   - 写入意图 (Intent)：数据写、日志提交、标记位三类；
//   - 块 (Block)：由固定数量扇区组成，每次数据写把块推进到下一代；
//   - 屏障 (Barrier)：有向边，要求目标意图落稳时源意图必须已经落稳；
//   - 撕裂预算 (TornBudget)：一次掉电中允许“半落”的意图数上限；
//   - 两个恢复器 R1/R2 各自只能看到一部分标记位。
//
// 复核器本身不写任何文件，输出仅写到标准输出。
package verifier

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
)

// Ref 是对某块某一“代”的引用（日志提交用）。
type Ref struct {
	Block int `json:"block"`
	Gen   int `json:"gen"`
}

// Marker 描述一个标记位意图：它声明对象 Obj 处于代 Gen。
// Block 可选；给出时陈旧判定精确到块，缺省时只要求该代存在任意完整块。
type Marker struct {
	Obj       string `json:"obj"`
	Gen       int    `json:"gen"`
	Block     int    `json:"block,omitempty"`
	VisibleTo []int  `json:"visibleTo"` // 恢复器编号，取值 1、2
}

// Intent 是一条合成写入意图。三种类型互斥：
//
//	Kind=write   数据写：Block/Gen/Sectors 有效；
//	Kind=commit  日志提交：Obj/Refs 有效，Refs 必须全部完整才允许确认；
//	Kind=marker  标记位：Marker 有效。
type Intent struct {
	ID      int     `json:"id"`
	Name    string  `json:"name,omitempty"`
	Kind    string  `json:"kind"` // write | commit | marker
	Block   int     `json:"block,omitempty"`
	Gen     int     `json:"gen,omitempty"`
	Sectors int     `json:"sectors,omitempty"`
	Obj     string  `json:"obj,omitempty"`
	Refs    []Ref   `json:"refs,omitempty"`
	Marker  *Marker `json:"marker,omitempty"`
}

// Barrier 是写入意图之间的顺序约束 Before -> After：
// After 落稳时 Before 必须已经落稳（全扇区落稳）。
type Barrier struct {
	Before int `json:"before"`
	After  int `json:"after"`
}

// BlockSpec 声明块的扇区数（Sectors<=0 时取默认 4）。
type BlockSpec struct {
	Block   int `json:"block"`
	Sectors int `json:"sectors"`
}

// Fixture 是扩展 JSON 的完整输入。
type Fixture struct {
	Writes     []Intent    `json:"writes"`
	Edges      []Barrier   `json:"edges"`
	Blocks     []BlockSpec `json:"blocks"`
	TornBudget int         `json:"tornBudget"`
	Recoverers []int       `json:"recoverers"`
}

// State 是一次掉电后的合成落盘状态。
// Masks[i] 是意图 i 的扇区位图：bit s=1 表示该扇区已落稳。
// 对无扇区的 commit/marker 意图，取值只能是 0 或 1（单位图位）。
type State struct {
	Masks []int
}

// Load 只读解析一个 JSON 夹具并做自洽性校验，绝不写回。
func Load(path string) (*Fixture, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var f Fixture
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, err
	}
	if err := f.Validate(); err != nil {
		return nil, err
	}
	return &f, nil
}

// N 返回写入意图数量。
func (f *Fixture) N() int { return len(f.Writes) }

// SectorCount 返回块 b 的每写扇区数。
func (f *Fixture) SectorCount(b int) int {
	for _, bs := range f.Blocks {
		if bs.Block == b {
			if bs.Sectors > 0 {
				return bs.Sectors
			}
			break
		}
	}
	return 4
}

// FullMask 返回意图 i 完整落稳时的位图。
func (f *Fixture) FullMask(i int) int {
	w := f.Writes[i]
	if w.Kind == "write" {
		return 1<<f.SectorCount(w.Block) - 1
	}
	return 1
}

// Validate 检查编号、类型、块代、屏障、恢复器编号的自洽性。
func (f *Fixture) Validate() error {
	if f.N() == 0 {
		return fmt.Errorf("writes 为空")
	}
	if f.TornBudget < 0 {
		return fmt.Errorf("tornBudget 不能为负")
	}
	ids := map[int]bool{}
	blockGen := map[int]int{} // 每块已出现的最大代，用于检查代必须按序推进
	for i, w := range f.Writes {
		if w.ID != i {
			return fmt.Errorf("writes[%d] 的 id=%d 不连续，必须等于下标", i, w.ID)
		}
		if ids[w.ID] {
			return fmt.Errorf("意图 id 重复: %d", w.ID)
		}
		ids[w.ID] = true
		switch w.Kind {
		case "write":
			if w.Sectors <= 0 {
				return fmt.Errorf("write 意图 %d 缺少 sectors", w.ID)
			}
			if w.Gen <= 0 {
				return fmt.Errorf("write 意图 %d 的 gen 必须为正", w.ID)
			}
			if prev, ok := blockGen[w.Block]; ok && w.Gen != prev+1 {
				return fmt.Errorf("块 %d 的代必须按序推进：出现 gen=%d，期望 %d", w.Block, w.Gen, prev+1)
			} else if !ok && w.Gen != 1 {
				return fmt.Errorf("块 %d 的第一代必须是 1，得到 %d", w.Block, w.Gen)
			}
			blockGen[w.Block] = w.Gen
		case "commit":
			if len(w.Refs) == 0 {
				return fmt.Errorf("commit 意图 %d 必须至少引用一个块代", w.ID)
			}
			if w.Obj == "" {
				return fmt.Errorf("commit 意图 %d 缺少 obj", w.ID)
			}
		case "marker":
			if w.Marker == nil {
				return fmt.Errorf("marker 意图 %d 缺少 marker 对象", w.ID)
			}
			if len(w.Marker.VisibleTo) == 0 {
				return fmt.Errorf("marker 意图 %d 没有任何恢复器可见", w.ID)
			}
			for _, r := range w.Marker.VisibleTo {
				if r != 1 && r != 2 {
					return fmt.Errorf("marker 意图 %d 的可见恢复器编号只能是 1 或 2，得到 %d", w.ID, r)
				}
			}
		default:
			return fmt.Errorf("意图 %d 的 kind 非法: %q", w.ID, w.Kind)
		}
	}
	// 引用必须指向模型中真实存在的块代。
	known := map[Ref]bool{}
	for _, w := range f.Writes {
		if w.Kind == "write" {
			known[Ref{Block: w.Block, Gen: w.Gen}] = true
		}
	}
	for _, w := range f.Writes {
		if w.Kind != "commit" {
			continue
		}
		for _, r := range w.Refs {
			if !known[r] {
				return fmt.Errorf("commit %d 引用了不存在的块代 block=%d gen=%d", w.ID, r.Block, r.Gen)
			}
		}
	}
	for _, e := range f.Edges {
		if e.Before < 0 || e.Before >= f.N() || e.After < 0 || e.After >= f.N() {
			return fmt.Errorf("屏障越界: %d -> %d", e.Before, e.After)
		}
		if e.Before == e.After {
			return fmt.Errorf("不允许自屏障: %d", e.Before)
		}
	}
	if len(f.Recoverers) == 0 {
		f.Recoverers = []int{1, 2}
	}
	for _, r := range f.Recoverers {
		if r != 1 && r != 2 {
			return fmt.Errorf("恢复器编号只能是 1 或 2，得到 %d", r)
		}
	}
	return nil
}

// Legal 判断一个掉电状态是否是“屏障与撕裂预算允许的落盘前缀”。
//
// 屏障语义：任何已落稳（含半落）的意图 y，其每条入屏障 x->y 都要求 x
// 完整落稳。半落意图的总数（write 取非空非满，commit/marker 取位图语义
// 下不会出现半落）不得超过撕裂预算。
func (f *Fixture) Legal(s State) bool {
	if len(s.Masks) != f.N() {
		return false
	}
	torn := 0
	for i, m := range s.Masks {
		if m < 0 || m > f.FullMask(i) {
			return false // 出现模型之外的扇区位
		}
		w := f.Writes[i]
		if w.Kind == "write" && m != 0 && m != f.FullMask(i) {
			torn++
		}
	}
	if torn > f.TornBudget {
		return false
	}
	for _, e := range f.Edges {
		if s.Masks[e.After] != 0 && s.Masks[e.Before] != f.FullMask(e.Before) {
			return false
		}
	}
	return true
}

// CanonicalCut 返回状态对应的“规范前缀切点”：最大的 k，使前 k 个意图
// 全部完整落稳。用于把带撕裂尾部的状态归并到前缀区间报告。
func (f *Fixture) CanonicalCut(s State) int {
	k := 0
	for i := range f.Writes {
		if s.Masks[i] != f.FullMask(i) {
			break
		}
		k++
	}
	return k
}

// String 渲染状态的合成编号，例如 1101|full/01/torn/0。
func (f *Fixture) FormatState(s State) string {
	out := ""
	for i, m := range s.Masks {
		if i > 0 {
			out += " "
		}
		full := f.FullMask(i)
		switch {
		case m == 0:
			out += fmt.Sprintf("w%d=0", i)
		case m == full:
			out += fmt.Sprintf("w%d=full", i)
		default:
			bits := ""
			for b := 0; b < f.SectorCount(f.Writes[i].Block); b++ {
				if m&(1<<b) != 0 {
					bits += "1"
				} else {
					bits += "0"
				}
			}
			out += fmt.Sprintf("w%d=%s(torn)", i, bits)
		}
	}
	return out
}

// IntSet 是合成编号字符串集合（对象 ID / 块代键）。
type IntSet map[string]bool

func (s IntSet) Sorted() []string {
	out := make([]string, 0, len(s))
	for k := range s {
		if s[k] {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

func intersect(a, b IntSet) IntSet {
	out := IntSet{}
	for k := range a {
		if b[k] {
			out[k] = true
		}
	}
	return out
}

// View 是单个恢复器在一次掉电状态下看到的世界。
type View struct {
	Recoverer       int
	CompleteGens    map[Ref]bool // 完整可读取的块代
	VisibleMarkers  map[string]Marker
	NaiveConfirmed  IntSet // 只凭“看到标记 + 提交意图落稳”就确认
	StrictConfirmed IntSet // 提交引用全部完整且标记代匹配才确认
	DuplicateObjs   IntSet // 同一对象看到多个不同代的已落稳标记
	StaleMarkers    IntSet // 标记声明的代在盘上并不完整
}

// Report 是一次状态在两个恢复器下的复核结论。
type Report struct {
	State           State
	Views           map[int]*View
	JointStrict     IntSet // 两恢复器可共同严格确认的隔离集合
	JointNaive      IntSet // 两恢复器 naive 交集（验收不能采信）
	Premature       bool
	Hazards         []string
	OldGenSpoof     bool
	RefOnlyCommit   bool
	DuplicateMarker bool
}

// Recover 让两个恢复器分别重放同一状态。
func (f *Fixture) Recover(s State) *Report {
	rep := &Report{State: s, Views: map[int]*View{}}

	// 1) 块代完整性：同一块上一代扇区不能冒充下一代。
	//    下一代只有在其全部扇区落稳时才成立；半落时恢复器只能读到
	//    上一个“完整代”，混合扇区按丢弃处理。
	complete := map[Ref]bool{}
	latestComplete := map[int]int{}
	oldGenSpoof := false
	for i, w := range f.Writes {
		if w.Kind != "write" {
			continue
		}
		r := Ref{Block: w.Block, Gen: w.Gen}
		if s.Masks[i] == f.FullMask(i) {
			complete[r] = true
			if w.Gen > latestComplete[w.Block] {
				latestComplete[w.Block] = w.Gen
			}
			continue
		}
		if s.Masks[i] != 0 {
			// 半落的下一代：任何已落稳扇区若被当作下一代内容读取就是冒充。
			oldGenSpoof = true
		}
	}

	// 2) 已落稳的日志提交及其引用完整性。
	commits := map[int]bool{}
	refOnly := false
	for i, w := range f.Writes {
		if w.Kind != "commit" || s.Masks[i] == 0 {
			continue
		}
		commits[i] = true
		for _, r := range w.Refs {
			if !complete[r] {
				refOnly = true // 提交记录落了，但指向的引用尚未落稳
			}
		}
	}

	for _, rid := range f.Recoverers {
		v := &View{
			Recoverer:       rid,
			CompleteGens:    complete,
			VisibleMarkers:  map[string]Marker{},
			NaiveConfirmed:  IntSet{},
			StrictConfirmed: IntSet{},
			DuplicateObjs:   IntSet{},
			StaleMarkers:    IntSet{},
		}

		// 3) 该恢复器可见、且已落稳的标记位。
		seenGen := map[string]map[int]bool{}
		for _, w := range f.Writes {
			if w.Kind != "marker" || s.Masks[w.ID] == 0 || w.Marker == nil {
				continue
			}
			visible := false
			for _, r := range w.Marker.VisibleTo {
				if r == rid {
					visible = true
					break
				}
			}
			if !visible {
				continue
			}
			m := *w.Marker
			v.VisibleMarkers[w.Name+fmt.Sprintf("#%d", w.ID)] = m
			if seenGen[m.Obj] == nil {
				seenGen[m.Obj] = map[int]bool{}
			}
			seenGen[m.Obj][m.Gen] = true
			if !markerGenComplete(complete, m) {
				v.StaleMarkers[m.Obj] = true
			}
		}
		for obj, gens := range seenGen {
			if len(gens) > 1 {
				v.DuplicateObjs[obj] = true
			}
		}

		// 4) naive 确认：提交意图落稳 + 能看到该对象任意标记。
		//    strict 确认：naive 条件之外，还要求提交引用全部完整、
		//    且可见标记声明的代与某个完整代一致（标记不得陈旧/重复）。
		for ci := range commits {
			w := f.Writes[ci]
			markers := markersFor(v, w.Obj)
			if len(markers) == 0 {
				continue
			}
			v.NaiveConfirmed[w.Obj] = true
			refsOK := true
			for _, r := range w.Refs {
				if !complete[r] {
					refsOK = false
				}
			}
			markerOK := len(markers) == 1 && !v.DuplicateObjs[w.Obj] && !v.StaleMarkers[w.Obj]
			if refsOK && markerOK {
				v.StrictConfirmed[w.Obj] = true
			}
		}
		rep.Views[rid] = v
	}

	// 5) 两恢复器共同结论取交集。
	var strict1, strict2, naive1, naive2 IntSet
	v1, v2 := rep.Views[1], rep.Views[2]
	if v1 != nil {
		strict1, naive1 = v1.StrictConfirmed, v1.NaiveConfirmed
	} else {
		strict1, naive1 = IntSet{}, IntSet{}
	}
	if v2 != nil {
		strict2, naive2 = v2.StrictConfirmed, v2.NaiveConfirmed
	} else {
		strict2, naive2 = IntSet{}, IntSet{}
	}
	rep.JointStrict = intersect(strict1, strict2)
	rep.JointNaive = intersect(naive1, naive2)

	dup := false
	for _, v := range rep.Views {
		if len(v.DuplicateObjs) > 0 {
			dup = true
		}
	}
	rep.OldGenSpoof = oldGenSpoof
	rep.RefOnlyCommit = refOnly
	rep.DuplicateMarker = dup
	for obj := range rep.JointNaive {
		if !rep.JointStrict[obj] {
			rep.Premature = true
			rep.Hazards = append(rep.Hazards, fmt.Sprintf("对象 %s 被 naive 共同确认但严格复核不成立", obj))
		}
	}
	sort.Strings(rep.Hazards)
	return rep
}

// markersFor 取出恢复器视图中某对象的全部可见已落稳标记。
func markersFor(v *View, obj string) []Marker {
	var out []Marker
	for _, m := range v.VisibleMarkers {
		if m.Obj == obj {
			out = append(out, m)
		}
	}
	return out
}

// markerGenComplete 判断标记声明的代是否对应一个完整块代。
// 标记绑定块时精确匹配该块，否则只要存在任意块的该代完整即视为代有效；
// 严格确认还会在调用处排除重复标记。
func markerGenComplete(complete map[Ref]bool, m Marker) bool {
	for r := range complete {
		if r.Gen != m.Gen {
			continue
		}
		if m.Block == 0 || r.Block == m.Block {
			return true
		}
	}
	return false
}

// EnsureState 便于测试构造状态。
func EnsureState(masks ...int) State { return State{Masks: append([]int{}, masks...)} }
