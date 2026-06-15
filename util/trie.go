// Package util provides generic data structures and utilities shared across tools.
package util

// Trie overview
//
// A trie maps hierarchical keys to accumulated values at every level of the hierarchy.
// Keys implement TrieKey: a key at depth 2 like "AA0000BB" decomposes as
//   Level(0) = "AA"        (root — coarsest)
//   Level(1) = "AA0000"    (mid)
//   Level(2) = "AA0000BB"  (leaf — finest)
//
// Insert writes to every ancestor node along the path, so each parent always holds the
// aggregate of all its descendants. This lets callers make majority decisions at a coarser
// level when finer-grained assignment is ambiguous — e.g. if a leaf code is split between
// two owners, the mid node reveals which owner dominates the broader area.

// TrieKey is the interface for a hierarchical trie key.
// Implementations must be comparable (usable as map keys) and support
// depth-based level decomposition for trie traversal.
type TrieKey interface {
	// Depth returns the level in the hierarchy: 0 = coarsest (root).
	Depth() int
	// Level returns the ancestor key at the given depth.
	// Returns itself when depth >= Depth().
	Level(depth int) TrieKey
	// String returns the canonical string representation.
	String() string
}

// Node is a generic node in a hierarchical trie keyed by TrieKey.
// V is the value type stored at each node; callers own all accumulation logic.
type Node[V any] struct {
	Children map[TrieKey]*Node[V]
	Value    V
}

func newNode[V any]() *Node[V] {
	return &Node[V]{Children: make(map[TrieKey]*Node[V])}
}

// Insert calls accumulate on the value at every node along the key's depth path,
// creating nodes as needed.
func Insert[V any](root map[TrieKey]*Node[V], key TrieKey, accumulate func(*V)) {
	node := root
	for d := 0; d <= key.Depth(); d++ {
		level := key.Level(d)
		if _, ok := node[level]; !ok {
			node[level] = newNode[V]()
		}
		n := node[level]
		accumulate(&n.Value)
		node = n.Children
	}
}

// Get traverses the trie and returns the node at the given key's depth, or nil.
func Get[V any](root map[TrieKey]*Node[V], key TrieKey) *Node[V] {
	node := root[key.Level(0)]
	for d := 1; d <= key.Depth(); d++ {
		if node == nil {
			return nil
		}
		node = node.Children[key.Level(d)]
	}
	return node
}

func subtreeAccounted[V any](key TrieKey, node *Node[V], set map[TrieKey]struct{}) bool {
	if _, ok := set[key]; ok {
		return true
	}
	if len(node.Children) == 0 {
		return false
	}
	for c, n := range node.Children {
		if !subtreeAccounted(c, n, set) {
			return false
		}
	}
	return true
}

func allChildrenAccounted[V any](node *Node[V], accounted map[TrieKey]struct{}) bool {
	for c, n := range node.Children {
		if !subtreeAccounted(c, n, accounted) {
			return false
		}
	}
	return true
}

func subtreeIntersects[V any](key TrieKey, node *Node[V], set map[TrieKey]struct{}) bool {
	if _, ok := set[key]; ok {
		return true
	}
	for c, n := range node.Children {
		if subtreeIntersects(c, n, set) {
			return true
		}
	}
	return false
}

func unionSets(a, b map[TrieKey]struct{}) map[TrieKey]struct{} {
	result := make(map[TrieKey]struct{}, len(a)+len(b))
	for k := range a {
		result[k] = struct{}{}
	}
	for k := range b {
		result[k] = struct{}{}
	}
	return result
}

// compressState holds the read-only inputs and the output accumulator for compressNode.
type compressState struct {
	included    map[TrieKey]struct{}
	accounted   map[TrieKey]struct{}
	excluded    map[TrieKey]struct{}
	allAssigned map[TrieKey]struct{}
	result      map[TrieKey]struct{}
}

// compressReduces reports whether replacing current fine-grained inclusions with a single
// parent code reduces the total entry count (1 + exclusions < current inclusions).
// Example: 5 included children → 1 parent + 2 excluded siblings = 3 entries. Reduces.
func compressReduces(code TrieKey, included, excluded map[TrieKey]struct{}) bool {
	d := code.Depth()
	nIncluded := 0
	for c := range included {
		if c.Depth() > d && c.Level(d) == code {
			nIncluded++
		}
	}
	nExcluded := 0
	for e := range excluded {
		if e.Depth() > d && e.Level(d) == code {
			nExcluded++
		}
	}
	return 1+nExcluded < nIncluded
}

func compressNode[V any](code TrieKey, node *Node[V], state compressState) {
	if _, ok := state.included[code]; ok {
		state.result[code] = struct{}{}
		return
	}
	if len(node.Children) == 0 {
		return
	}
	if allChildrenAccounted(node, state.accounted) {
		childCount := len(node.Children)
		includedChildCount := 0
		hasOtherSettlement := false
		for c, n := range node.Children {
			if subtreeIntersects(c, n, state.included) {
				includedChildCount++
			} else if subtreeIntersects(c, n, state.allAssigned) {
				if code.Depth() == 0 {
					if _, alreadyExcluded := state.excluded[c]; !alreadyExcluded {
						hasOtherSettlement = true
					}
				} else {
					hasOtherSettlement = true
				}
			}
		}
		if !hasOtherSettlement && includedChildCount*2 > childCount+1 && compressReduces(code, state.included, state.excluded) {
			state.result[code] = struct{}{}
		} else {
			for childCode, childNode := range node.Children {
				compressNode(childCode, childNode, state)
			}
		}
		return
	}
	for childCode, childNode := range node.Children {
		compressNode(childCode, childNode, state)
	}
}

// CompressCodes replaces fine-grained codes with coarser parent codes where possible.
// CBS rounds all published counts to the nearest 5, so each independent area code in a
// settlement's set adds one rounding term. More codes = more cumulative rounding error.
// A group of sibling codes is compressed to their parent when doing so reduces the total
// entry count and no sibling belongs to a different settlement (which would make the
// parent ambiguous).
func CompressCodes[V any](codes, excluded map[TrieKey]struct{}, tree map[TrieKey]*Node[V], allAssigned map[TrieKey]struct{}) map[TrieKey]struct{} {
	if len(codes) == 0 {
		return codes
	}
	state := compressState{
		included:    codes,
		accounted:   unionSets(codes, excluded),
		excluded:    excluded,
		allAssigned: allAssigned,
		result:      make(map[TrieKey]struct{}),
	}
	roots := make(map[TrieKey]struct{})
	for code := range codes {
		roots[code.Level(0)] = struct{}{}
	}
	for root := range roots {
		rootNode, ok := tree[root]
		if !ok {
			for code := range codes {
				if code.Level(0) == root {
					state.result[code] = struct{}{}
				}
			}
		} else {
			compressNode(root, rootNode, state)
		}
	}
	return state.result
}
