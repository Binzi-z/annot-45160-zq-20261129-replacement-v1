// powercut 是只读断电复核命令行工具。
// 子命令：
//
//	published <json>  适配仓库随附的最小合成 JSON
//	tiny <json>       扩展 JSON 的微型穷举 + 最短坏状态 + 约束综合
//	bench             确定性大样本：cut 扫描并修改一条屏障后重检前缀范围
//
// 工具只读取 JSON 与合成编号，不写任何文件。
package main

import (
	"fmt"
	"os"
	"sort"
	"strings"

	"example.invalid/localfixture/verifier"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(1)
	}
	var err error
	switch os.Args[1] {
	case "published":
		if len(os.Args) != 3 {
			usage()
			os.Exit(1)
		}
		err = runTiny(os.Args[2], true)
	case "tiny":
		if len(os.Args) != 3 {
			usage()
			os.Exit(1)
		}
		err = runTiny(os.Args[2], false)
	case "bench":
		err = runBench(os.Args[2:])
	default:
		usage()
		os.Exit(1)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "复核失败:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, strings.TrimSpace(`
用法:
  powercut published <fixture.json>   最小合成输入（writes/edges/generations）
  powercut tiny <fixture.json>        扩展输入的微型穷举复核
  powercut bench [n blocks sectors torn seed]
                                      大样本实测（默认 240 12 4 2 45160）
`))
}

const enumMax = 2_000_000

func runTiny(path string, published bool) error {
	var f *verifier.Fixture
	var err error
	if published {
		f, err = verifier.LoadPublished(path)
	} else {
		f, err = verifier.Load(path)
	}
	if err != nil {
		return err
	}
	fmt.Println("================ 只读断电复核报告（微型穷举） ================")
	fmt.Printf("输入: %s（只读）\n", path)
	fmt.Printf("意图数=%d 屏障数=%d 撕裂预算=%d 恢复器=%v\n\n",
		f.N(), len(f.Edges), f.TornBudget, f.Recoverers)

	fmt.Println("【写入意图与块代】")
	for _, w := range f.Writes {
		switch w.Kind {
		case "write":
			fmt.Printf("  w%d %-10s block%d gen%d 扇区=%d\n", w.ID, w.Name, w.Block, w.Gen, w.Sectors)
		case "commit":
			refs := make([]string, len(w.Refs))
			for i, r := range w.Refs {
				refs[i] = fmt.Sprintf("b%d#g%d", r.Block, r.Gen)
			}
			fmt.Printf("  w%d %-10s commit %s -> %s\n", w.ID, w.Name, w.Obj, strings.Join(refs, ","))
		case "marker":
			fmt.Printf("  w%d %-10s marker %s gen%d 可见=%v\n",
				w.ID, w.Name, w.Marker.Obj, w.Marker.Gen, w.Marker.VisibleTo)
		}
	}
	fmt.Println("\n【屏障顺序约束】")
	if len(f.Edges) == 0 {
		fmt.Println("  （无）")
	}
	for _, e := range f.Edges {
		fmt.Printf("  w%d -> w%d\n", e.Before, e.After)
	}

	enum, err := f.Enumerate(enumMax)
	if err != nil {
		return err
	}
	fmt.Printf("\n【状态空间】位图赋值总数=%d，合法落盘前缀=%d，被屏障/预算拒绝=%d\n",
		enum.TotalCandidates, len(enum.LegalStates), enum.IllegalCount)

	fmt.Println("\n【每种合法前缀下两恢复器共同严格确认的隔离集合】")
	cuts := make([]int, 0, len(enum.CutGroups))
	for k := range enum.CutGroups {
		cuts = append(cuts, k)
	}
	sort.Ints(cuts)
	for _, k := range cuts {
		sets := enum.CutGroups[k]
		always := verifier.JointSetAcross(sets)
		fmt.Printf("  规范切点 k=%d 合法状态数=%d  该切点所有状态共同严格集合=%v\n",
			k, len(sets), showSet(always))
	}
	fmt.Println("\n  逐合法状态明细:")
	for i, s := range enum.LegalStates {
		rep := enum.Reports[i]
		fmt.Printf("  - %s | 共同严格=%v 共同naive=%v",
			f.FormatState(s), showSet(rep.JointStrict), showSet(rep.JointNaive))
		if rep.Premature {
			fmt.Printf("  <<< 过早确认: %s", strings.Join(rep.Hazards, "；"))
		}
		fmt.Println()
	}

	fmt.Println("\n【三类危害核对】")
	fmt.Printf("  只落引用（提交落稳但引用块代不完整）: %v\n", anyHazard(enum, func(r *verifier.Report) bool { return r.RefOnlyCommit }))
	fmt.Printf("  部分扇区旧代（半落的新一代扇区）    : %v\n", anyHazard(enum, func(r *verifier.Report) bool { return r.OldGenSpoof }))
	fmt.Printf("  标记位重复（同对象多代标记同时可见）: %v\n", anyHazard(enum, func(r *verifier.Report) bool { return r.DuplicateMarker }))

	if len(enum.BadStates) == 0 {
		fmt.Println("\n【结论】未发现过早确认，所有合法前缀下 naive 与严格确认一致。")
		return nil
	}
	shortest := f.ShortestBad(enum.BadStates)
	fmt.Printf("\n【过早确认】合法前缀中 %d 个状态存在过早确认。\n", len(enum.BadStates))
	fmt.Println("最短可重放掉电状态（完整落稳意图最少、扇区数最少）:")
	fmt.Println("  " + f.FormatState(shortest.State))
	fmt.Println("  危害: " + strings.Join(shortest.Hazards, "；"))
	for rid, v := range shortest.Views {
		fmt.Printf("  恢复器R%d: 完整块代=%v naive=%v strict=%v 重复标记=%v 陈旧标记=%v\n",
			rid, refs(v.CompleteGens), showSet(v.NaiveConfirmed), showSet(v.StrictConfirmed),
			showSet(v.DuplicateObjs), showSet(v.StaleMarkers))
	}

	edges, residual, finalBad, err := f.SynthesizeConstraints(enumMax)
	if err != nil {
		return err
	}
	fmt.Println("\n【必要的额外顺序约束（不可冗余）】")
	if len(edges) == 0 {
		fmt.Println("  顺序约束无法消除该缺陷，必须依靠严格恢复规则（代标签/标记去重）。")
	}
	for i, e := range edges {
		fmt.Printf("  约束%d: w%d -> w%d  %s\n", i+1, e.Before, e.After, e.Reason)
		fmt.Println("    单独拿掉该约束时的反例:")
		for _, line := range e.WitnessText {
			fmt.Println("      · " + line)
		}
	}
	fmt.Printf("\n  加入全部约束后重新穷举：剩余过早确认状态=%d\n", finalBad)
	if len(residual) > 0 {
		fmt.Println("  以下残余缺陷无法靠加边消除，严格恢复器必须直接拒绝：")
		shown := map[string]bool{}
		for _, r := range residual {
			k := fmt.Sprint(r.State.Masks)
			if shown[k] {
				continue
			}
			shown[k] = true
			fmt.Println("    · " + f.FormatState(r.State) + " — " + strings.Join(r.Hazards, "；"))
			if len(shown) >= 5 {
				fmt.Println("    · （其余从略）")
				break
			}
		}
	}
	fmt.Println("\n【验收结论】FAIL：存在可重放的过早确认；仅当上述约束全部生效且严格规则启用时方可采信。")
	return nil
}

func runBench(args []string) error {
	cfg := verifier.GenConfig{NIntents: 240, NBlocks: 12, Sectors: 4, Torn: 2, Seed: 45160, EdgePct: 8}
	if len(args) >= 1 {
		if _, err := fmt.Sscanf(strings.Join(args, " "), "%d %d %d %d %d",
			&cfg.NIntents, &cfg.NBlocks, &cfg.Sectors, &cfg.Torn, &cfg.Seed); err != nil {
			return fmt.Errorf("bench 参数解析失败: %w", err)
		}
	}
	f := verifier.GenFixture(cfg)
	res, err := verifier.Bench(f, nil, "")
	if err != nil {
		return err
	}
	fmt.Println("================ 大样本实测（cut 前缀分析） ================")
	fmt.Printf("合成参数: 意图=%d 块=%d 扇区/写=%d 撕裂预算=%d 种子=%d 屏障密度=%d%%\n",
		cfg.NIntents, cfg.NBlocks, cfg.Sectors, cfg.Torn, cfg.Seed, cfg.EdgePct)
	fmt.Printf("屏障数=%d 扫描 cut 数=%d 耗时=%v\n", len(f.Edges), len(res.Stats), res.Elapsed)
	fmt.Println("说明: cut 模式对每个切点枚举基础前缀加至多一个撕裂尾部（预算>1 时为下采样，每个状态仍严格判定）。")
	fmt.Printf("合法前缀总计=%d 含过早确认的前缀=%d 出问题的切点=%v\n",
		res.TotalLegal, res.TotalBad, verifier.SortedBadCuts(res.BadCuts))

	fmt.Println("\n各 cut 摘要（仅展示有确认或有坏前缀的切点，最多 20 行）:")
	printed := 0
	for _, st := range res.Stats {
		if st.BadPrefixes == 0 && len(st.JointStrict) == 0 {
			continue
		}
		fmt.Printf("  k=%3d 合法=%3d 坏=%3d 共同严格=%v\n",
			st.Cut, st.LegalPrefixes, st.BadPrefixes, showSet(st.JointStrict))
		printed++
		if printed >= 20 {
			fmt.Println("  ...（后续切点从略）")
			break
		}
	}

	if res.ModifiedEdge != nil {
		e := res.ModifiedEdge
		fmt.Printf("\n【屏障修改】%s 屏障 w%d -> w%d，仅重新检查 cut ∈ [%d, %d]\n",
			res.ModifiedKind, e.Before, e.After, res.RecheckLow, res.RecheckHigh)
		fmt.Println("  cut  改前合法 改后合法 改前坏 改后坏 改前共同严格 -> 改后共同严格")
		for i, before := range res.BeforeRecheck {
			after := res.AfterRecheck[i]
			fmt.Printf("  %3d  %6d %6d %6d %6d  %v -> %v\n",
				before.Cut, before.LegalPrefixes, after.LegalPrefixes,
				before.BadPrefixes, after.BadPrefixes,
				showSet(before.JointStrict), showSet(after.JointStrict))
		}
		fmt.Printf("\n范围内合法前缀变化=%d（正数=修改后新增合法空间），坏前缀变化=%d，发生变化的 cut 数=%d\n",
			res.LegalDelta, res.BadDelta, res.ChangedCutCount)
		fmt.Println("范围外 cut 与屏障端点无关，无需重检（屏障只约束两端点之间的落盘顺序）。")
	}
	return nil
}

func anyHazard(enum *verifier.EnumerationResult, pred func(*verifier.Report) bool) bool {
	for _, r := range enum.Reports {
		if pred(r) {
			return true
		}
	}
	return false
}

func showSet(s verifier.IntSet) []string {
	out := s.Sorted()
	if len(out) == 0 {
		return []string{}
	}
	return out
}

func refs(m map[verifier.Ref]bool) []string {
	var out []string
	for r := range m {
		out = append(out, fmt.Sprintf("b%d#g%d", r.Block, r.Gen))
	}
	sort.Strings(out)
	return out
}
