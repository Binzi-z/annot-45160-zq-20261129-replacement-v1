package verifier

import (
	"encoding/json"
	"fmt"
	"os"
)

// PublishedFixture 对应仓库根目录随附的最小合成输入：
//
//	{"writes":[...名字...], "edges":[[i,j]...], "tornBudget":T, "generations":[...]}
//
// 它只给写入名字与屏障，复核器按命名约定推断类型并补齐合成编号，
// 全程只读 JSON，不引入任何磁盘镜像内容。
type PublishedFixture struct {
	Writes      []string `json:"writes"`
	Edges       [][]int  `json:"edges"`
	TornBudget  int      `json:"tornBudget"`
	Generations []int    `json:"generations"`
}

// LoadPublished 读取并转换最小输入为完整模型。
// 命名约定（小写包含匹配）：
//
//	payload/data  -> 双扇区数据写，块 0，代按 generations 轮转；
//	pointer/commit-> 日志提交，引用当前最新块代；
//	marker/mark   -> 标记位，两个恢复器均可见。
func LoadPublished(path string) (*Fixture, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var p PublishedFixture
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if len(p.Writes) == 0 {
		return nil, fmt.Errorf("published fixture: writes 为空")
	}
	if len(p.Generations) < 2 {
		return nil, fmt.Errorf("published fixture: generations 至少需要两个不同代")
	}
	f := &Fixture{TornBudget: p.TornBudget, Recoverers: []int{1, 2}}
	f.Blocks = []BlockSpec{{Block: 0, Sectors: 2}}
	latestGen := 0
	gi := 0
	var lastRef Ref
	haveWrite := false
	for i, name := range p.Writes {
		switch {
		case containsAny(name, "payload", "data", "write"):
			gen := p.Generations[gi%len(p.Generations)]
			gi++
			latestGen = gen
			f.Writes = append(f.Writes, Intent{
				ID: i, Name: name, Kind: "write",
				Block: 0, Gen: gen, Sectors: 2,
			})
			lastRef = Ref{Block: 0, Gen: gen}
			haveWrite = true
		case containsAny(name, "pointer", "commit", "log"):
			if !haveWrite {
				return nil, fmt.Errorf("published fixture: %s 之前没有任何数据写", name)
			}
			f.Writes = append(f.Writes, Intent{
				ID: i, Name: name, Kind: "commit",
				Obj: "obj0", Refs: []Ref{lastRef},
			})
		case containsAny(name, "marker", "mark"):
			gen := latestGen
			if gen == 0 && len(p.Generations) > 0 {
				gen = p.Generations[0]
			}
			f.Writes = append(f.Writes, Intent{
				ID: i, Name: name, Kind: "marker",
				Marker: &Marker{Obj: "obj0", Gen: gen, Block: 0, VisibleTo: []int{1, 2}},
			})
		default:
			return nil, fmt.Errorf("published fixture: 无法从名字 %q 推断意图类型", name)
		}
	}
	for _, e := range p.Edges {
		if len(e) != 2 || e[0] < 0 || e[0] >= len(p.Writes) || e[1] < 0 || e[1] >= len(p.Writes) {
			return nil, fmt.Errorf("published fixture: 屏障越界 %v", e)
		}
		f.Edges = append(f.Edges, Barrier{Before: e[0], After: e[1]})
	}
	if err := f.Validate(); err != nil {
		return nil, err
	}
	return f, nil
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if len(sub) > 0 && indexFold(s, sub) >= 0 {
			return true
		}
	}
	return false
}

// indexFold 是不依赖 strings 包的小写包含匹配（输入本身就是合成 ASCII 名）。
func indexFold(s, sub string) int {
	if len(sub) == 0 {
		return 0
	}
	for i := 0; i+len(sub) <= len(s); i++ {
		match := true
		for j := 0; j < len(sub); j++ {
			a, b := s[i+j], sub[j]
			if a >= 'A' && a <= 'Z' {
				a += 'a' - 'A'
			}
			if a != b {
				match = false
				break
			}
		}
		if match {
			return i
		}
	}
	return -1
}
