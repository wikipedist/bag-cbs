// Area code assignment algorithm
//
// BAG address data tells us which settlement each (postcode, house number) belongs to.
// CBS publishes population statistics per area code: postcodes (PC4 → PC5 → PC6) and
// administrative areas (municipality → district → neighbourhood). To turn CBS counts into per-settlement
// populations we need to know which area codes belong to which settlement.
//
// Step 1 — Build a trie from BAG addresses (BuildPostcodeTree / BuildCBSTree).
//   Each address increments the count for its settlement at every ancestor node, so a
//   parent node always reflects the total of all its children.
//
// Step 2 — Assign codes to settlements (mapCodesToSettlements).
//   For each root code:
//     • If all addresses belong to one settlement → assign the whole root code.
//     • Otherwise recurse into child codes to find finer-grained boundaries.
//   At a leaf code shared by multiple settlements ("mixed leaf"), resolve the conflict:
//     a. Merge: all IDs are aliases of the same primary in bag_settlement_splits.json.
//     b. Majority: one settlement holds ≥ 75 % of addresses (or ≥ 50 % for small samples).
//     c. Ancestor majority: walk up through ancestor nodes; use the nearest one with a majority.
//     d. Fallback: use the settlement that dominates the root code, or the most common one.
//
// Step 3 — Snap outliers (postcode trees only).
//   A leaf with ≤ 2 addresses in a minority settlement is treated as a data artefact
//   (a house near a boundary that CBS maps differently from BAG) and reassigned to the
//   root-dominant settlement. CBS trees use deduplicated buurt counts, so one buurt is
//   always real territory and should never be snapped.
//
// Step 4 — Build exclusion map (buildExclusionMap).
//   For settlements that own only some children of a shared root, record the sibling
//   codes they do NOT own. Used later when summing residents: instead of summing our
//   included children, subtract the excluded ones from the root total to avoid
//   accumulating multiple CBS rounding terms.
//
// Step 5 — Compress codes (CompressCodeMap).
//   Replace groups of sibling codes with their parent where this reduces the count of
//   independent rounding terms without absorbing codes belonging to other settlements.

package main

import (
	"maps"
	"math"

	"bag/bagextract"
	"bag/cbsextract"
	"bag/util"
)

const (
	majorityThreshold = 0.75
	majorityMinSample = 10
)

// addrCounts is the per-settlement address count stored at every trie node.
type addrCounts = map[bagextract.SettlementID]int

// AddrNode is a trie node storing per-settlement address counts.
type AddrNode = util.Node[addrCounts]

// ConflictResolution describes how a mixed-leaf area code was resolved.
type ConflictResolution int

const (
	ConflictMerged ConflictResolution = iota
	ConflictMajority
	ConflictMajorityAncestor
	ConflictUnresolved
)

func (r ConflictResolution) String() string {
	switch r {
	case ConflictMerged:
		return "Merged"
	case ConflictMajority:
		return "Majority"
	case ConflictMajorityAncestor:
		return "MajorityAncestor"
	default:
		return "Unresolved"
	}
}

// ConflictInfo records how a mixed-leaf code was resolved.
type ConflictInfo struct {
	AddressCounts    map[bagextract.SettlementID]int
	Resolution       ConflictResolution
	Winner           bagextract.SettlementID
	ContextAddresses map[bagextract.SettlementID]int // nil for simple resolutions
}

// onlyKey returns the single key of a one-element map. Undefined for empty or multi-element maps.
func onlyKey[K comparable, V any](m map[K]V) K {
	for key := range m {
		return key
	}
	var zero K
	return zero
}

func totalAddressCount(counts map[bagextract.SettlementID]int) int {
	total := 0
	for _, count := range counts {
		total += count
	}
	return total
}

// dominantSettlement returns the settlement with the most addresses, and whether it is unambiguous (no ties).
func dominantSettlement(counts map[bagextract.SettlementID]int) (dominant bagextract.SettlementID, unambiguous bool) {
	bestCount := -1
	var bestSettlementID bagextract.SettlementID
	ties := 0
	for settlementID, count := range counts {
		if count > bestCount {
			bestCount = count
			bestSettlementID = settlementID
			ties = 1
		} else if count == bestCount {
			ties++
		}
	}
	return bestSettlementID, ties == 1
}

func addCodeToMap(codeMap map[bagextract.SettlementID]map[util.TrieKey]struct{}, settlementID bagextract.SettlementID, code util.TrieKey) {
	if _, ok := codeMap[settlementID]; !ok {
		codeMap[settlementID] = make(map[util.TrieKey]struct{})
	}
	codeMap[settlementID][code] = struct{}{}
}

// filterToActiveSettlements returns the subset of settlement IDs that have a known municipality.
func filterToActiveSettlements(
	settlementIDs map[bagextract.SettlementID]struct{},
	settlementMunicipality map[bagextract.SettlementID]int32,
) map[bagextract.SettlementID]struct{} {
	result := make(map[bagextract.SettlementID]struct{}, len(settlementIDs))
	for settlementID := range settlementIDs {
		if municipalityID, ok := settlementMunicipality[settlementID]; ok && municipalityID != -1 {
			result[settlementID] = struct{}{}
		}
	}
	return result
}

// ComputeMatchStats returns the match percentage and total address count for the assigned codes.
// matchPct is the percentage of addresses in the codes that belong to the given settlement IDs.
func ComputeMatchStats(
	codes map[util.TrieKey]struct{},
	tree map[util.TrieKey]*AddrNode,
	settlementID bagextract.SettlementID,
) (matchPct float64, total int) {
	var settlementTotal int
	for code := range codes {
		node := util.Get(tree, code)
		if node == nil {
			continue
		}
		for nodeSettlementID, count := range node.Value {
			if nodeSettlementID == settlementID {
				settlementTotal += count
			}
			total += count
		}
	}
	if total == 0 {
		return 0, 0
	}
	return math.Round(float64(settlementTotal)/float64(total)*1000) / 10, total
}

// pruneExclusionMap removes exclusions that cannot reduce rounding errors
// (only useful when the settlement holds a root-level code).
func pruneExclusionMap(
	exclusionMap map[bagextract.SettlementID]map[util.TrieKey]struct{},
	compressedCodeMap map[bagextract.SettlementID]map[util.TrieKey]struct{},
) map[bagextract.SettlementID]map[util.TrieKey]struct{} {
	result := make(map[bagextract.SettlementID]map[util.TrieKey]struct{})
	for settlementID, excluded := range exclusionMap {
		rootCodesForSettlement := make(map[util.TrieKey]struct{})
		for code := range compressedCodeMap[settlementID] {
			if code.Depth() == 0 {
				rootCodesForSettlement[code] = struct{}{}
			}
		}
		if len(rootCodesForSettlement) == 0 {
			continue
		}
		usefulExclusions := make(map[util.TrieKey]struct{})
		for excludedCode := range excluded {
			if _, ok := rootCodesForSettlement[excludedCode.Level(0)]; ok {
				usefulExclusions[excludedCode] = struct{}{}
			}
		}
		if len(usefulExclusions) > 0 {
			result[settlementID] = usefulExclusions
		}
	}
	return result
}

// leafResolution is the result of resolving a mixed-leaf area code.
type leafResolution struct {
	winner           bagextract.SettlementID
	resolution       ConflictResolution
	contextAddresses map[bagextract.SettlementID]int // nil for simple resolutions
}

// resolveMixedLeaf picks a winner settlement for an area code shared by multiple settlements.
// It first tries to merge split settlements, then looks for a majority, then falls back to
// the parent context or the root dominant.
func resolveMixedLeaf(
	addressCounts map[bagextract.SettlementID]int,
	ancestorAddressCounts []addrCounts,
	rootDominant bagextract.SettlementID,
	remap map[bagextract.SettlementID]bagextract.SettlementID,
) leafResolution {
	total := totalAddressCount(addressCounts)
	mostCommonSettlement, _ := dominantSettlement(addressCounts)

	// Collapse split settlement IDs to their primary, then check if only one remains.
	primarySettlements := make(map[bagextract.SettlementID]struct{})
	for settlementID := range addressCounts {
		primary := settlementID
		if remapped, ok := remap[settlementID]; ok {
			primary = remapped
		}
		primarySettlements[primary] = struct{}{}
	}

	if len(primarySettlements) == 1 {
		return leafResolution{winner: onlyKey(primarySettlements), resolution: ConflictMerged}
	}

	if total >= majorityMinSample && float64(addressCounts[mostCommonSettlement]) > float64(total)*majorityThreshold {
		return leafResolution{winner: mostCommonSettlement, resolution: ConflictMajority}
	}

	// Fall back to the nearest ancestor with a majority.
	threshold := majorityThreshold
	if total < majorityMinSample {
		threshold = 0.5
	}
	var contextAddresses map[bagextract.SettlementID]int
	for _, ancestorCounts := range ancestorAddressCounts {
		if contextAddresses == nil {
			contextAddresses = ancestorCounts
		}
		ancestorMost, _ := dominantSettlement(ancestorCounts)
		ancestorTotal := totalAddressCount(ancestorCounts)
		if float64(ancestorCounts[ancestorMost]) > float64(ancestorTotal)*threshold {
			return leafResolution{
				winner:           ancestorMost,
				resolution:       ConflictMajorityAncestor,
				contextAddresses: contextAddresses,
			}
		}
	}

	// No majority found anywhere; use the root dominant or the most common settlement.
	winner := mostCommonSettlement
	if rootDominant != 0 {
		winner = rootDominant
	}
	return leafResolution{
		winner:           winner,
		resolution:       ConflictUnresolved,
		contextAddresses: contextAddresses,
	}
}

// mapSubtree assigns child codes to settlements recursively.
// ancestorAddressCounts holds the address-count snapshots of ancestor nodes, nearest first;
// used to break ties at mixed leaf nodes by looking at the broader context.
func mapSubtree(
	parent *AddrNode,
	rootDominant bagextract.SettlementID,
	ancestorAddressCounts []addrCounts,
	remap map[bagextract.SettlementID]bagextract.SettlementID,
	allConflicts map[util.TrieKey]ConflictInfo,
	snapOutliers bool,
) map[bagextract.SettlementID]map[util.TrieKey]struct{} {
	result := make(map[bagextract.SettlementID]map[util.TrieKey]struct{})

	for childCode, child := range parent.Children {
		if len(child.Value) == 1 {
			settlementID := onlyKey(child.Value)
			// Snap tiny outliers back to the root dominant (postcode trees only).
			if snapOutliers && rootDominant != 0 && settlementID != rootDominant && totalAddressCount(child.Value) <= 2 {
				settlementID = rootDominant
			}
			addCodeToMap(result, settlementID, childCode)

		} else if len(child.Children) > 0 {
			childMap := mapSubtree(child, rootDominant, append([]addrCounts{child.Value}, ancestorAddressCounts...), remap, allConflicts, snapOutliers)
			if len(childMap) == 1 {
				addCodeToMap(result, onlyKey(childMap), childCode)
			} else {
				for settlementID, codes := range childMap {
					for code := range codes {
						addCodeToMap(result, settlementID, code)
					}
				}
			}

		} else {
			// Mixed leaf: multiple settlements share this area code with no children to split on.
			resolved := resolveMixedLeaf(child.Value, ancestorAddressCounts, rootDominant, remap)
			addCodeToMap(result, resolved.winner, childCode)
			allConflicts[childCode] = ConflictInfo{
				AddressCounts:    maps.Clone(child.Value),
				Resolution:       resolved.resolution,
				Winner:           resolved.winner,
				ContextAddresses: resolved.contextAddresses,
			}
		}
	}
	return result
}

// mapCodesToSettlements assigns area codes to settlements using the hierarchy.
// remap maps secondary settlement IDs to their primary (for settlement splits).
// snapOutliers controls whether single-settlement child nodes with ≤2 addresses are snapped
// to the root dominant. Use true for postcode trees (physical addresses, ≤2 = outlier),
// false for CBS trees (deduplicated buurt counts, 1 buurt = legitimate territory).
func mapCodesToSettlements(
	tree map[util.TrieKey]*AddrNode,
	remap map[bagextract.SettlementID]bagextract.SettlementID,
	snapOutliers bool,
) (map[bagextract.SettlementID]map[util.TrieKey]struct{}, map[util.TrieKey]ConflictInfo) {
	codeMap := make(map[bagextract.SettlementID]map[util.TrieKey]struct{})
	allConflicts := make(map[util.TrieKey]ConflictInfo)

	for rootCode, rootNode := range tree {
		if len(rootNode.Value) == 1 {
			addCodeToMap(codeMap, onlyKey(rootNode.Value), rootCode)
			continue
		}
		rootDominant, unambiguous := dominantSettlement(rootNode.Value)
		if !unambiguous {
			rootDominant = 0 // tied at root → no dominant
		}
		childMap := mapSubtree(rootNode, rootDominant, []addrCounts{rootNode.Value}, remap, allConflicts, snapOutliers)
		if len(childMap) == 1 {
			addCodeToMap(codeMap, onlyKey(childMap), rootCode)
		} else {
			for settlementID, codes := range childMap {
				for code := range codes {
					addCodeToMap(codeMap, settlementID, code)
				}
			}
		}
	}
	return codeMap, allConflicts
}

// addSubRootExclusions records the area codes to exclude for a sub-root that is not directly
// included in a settlement. If any leaf of the sub-root is included, the non-included leaves
// are excluded individually; otherwise the sub-root itself is excluded.
func addSubRootExclusions(
	exclusionMap map[bagextract.SettlementID]map[util.TrieKey]struct{},
	settlementID bagextract.SettlementID,
	subRootCode util.TrieKey,
	subRootNode *AddrNode,
	includedCodes map[util.TrieKey]struct{},
) {
	hasIncludedLeaf := false
	for leafCode := range subRootNode.Children {
		if _, ok := includedCodes[leafCode]; ok {
			hasIncludedLeaf = true
			break
		}
	}
	if hasIncludedLeaf {
		for leafCode := range subRootNode.Children {
			if _, ok := includedCodes[leafCode]; !ok {
				addCodeToMap(exclusionMap, settlementID, leafCode)
			}
		}
	} else {
		addCodeToMap(exclusionMap, settlementID, subRootCode)
	}
}

// buildExclusionMap finds sub-root area codes that are NOT in a settlement's
// inclusion set, to enable the "root-total minus excluded" resident calculation.
func buildExclusionMap(
	codeMap map[bagextract.SettlementID]map[util.TrieKey]struct{},
	tree map[util.TrieKey]*AddrNode,
) map[bagextract.SettlementID]map[util.TrieKey]struct{} {
	exclusionMap := make(map[bagextract.SettlementID]map[util.TrieKey]struct{})

	for settlementID, codes := range codeMap {
		codesByRoot := make(map[util.TrieKey]map[util.TrieKey]struct{})
		for code := range codes {
			if code.Depth() == 0 {
				continue
			}
			root := code.Level(0)
			if codesByRoot[root] == nil {
				codesByRoot[root] = make(map[util.TrieKey]struct{})
			}
			codesByRoot[root][code] = struct{}{}
		}

		for root, includedCodes := range codesByRoot {
			if len(includedCodes) <= 1 {
				continue
			}
			rootNode, ok := tree[root]
			if !ok {
				continue
			}
			for subRootCode, subRootNode := range rootNode.Children {
				if _, included := includedCodes[subRootCode]; included {
					continue
				}
				addSubRootExclusions(exclusionMap, settlementID, subRootCode, subRootNode, includedCodes)
			}
		}
	}
	return exclusionMap
}

// CompressCodeMap replaces fine-grained codes with coarser parent codes where possible,
// to minimise the number of independent CBS rounding contributions.
// Compression is blocked when a non-included child of the candidate parent is actively
// assigned to another settlement — those codes cannot be subsumed.
func CompressCodeMap(
	codeMap map[bagextract.SettlementID]map[util.TrieKey]struct{},
	exclusionMap map[bagextract.SettlementID]map[util.TrieKey]struct{},
	tree map[util.TrieKey]*AddrNode,
) map[bagextract.SettlementID]map[util.TrieKey]struct{} {
	allAssigned := make(map[util.TrieKey]struct{})
	for _, codes := range codeMap {
		for code := range codes {
			allAssigned[code] = struct{}{}
		}
	}
	result := make(map[bagextract.SettlementID]map[util.TrieKey]struct{}, len(codeMap))
	for settlementID, codes := range codeMap {
		result[settlementID] = util.CompressCodes(codes, exclusionMap[settlementID], tree, allAssigned)
	}
	return result
}

func buildTree(
	addressMap bagextract.AddressSettlementMap,
	settlementMunicipality map[bagextract.SettlementID]int32,
	keyFor func(bagextract.AddressKey) (util.TrieKey, bool),
) map[util.TrieKey]*AddrNode {
	root := make(map[util.TrieKey]*AddrNode)
	for addrKey, settlementIDs := range addressMap {
		key, ok := keyFor(addrKey)
		if !ok {
			continue
		}
		validSettlements := filterToActiveSettlements(settlementIDs, settlementMunicipality)
		if len(validSettlements) == 0 {
			continue
		}
		util.Insert(root, key, func(addressCount *addrCounts) {
			if *addressCount == nil {
				*addressCount = make(addrCounts, len(validSettlements))
			}
			for settlementID := range validSettlements {
				(*addressCount)[settlementID]++
			}
		})
	}
	return root
}

// BuildPostcodeTree builds a PC4→PC5→PC6 tree from the BAG address map.
func BuildPostcodeTree(
	addressMap bagextract.AddressSettlementMap,
	settlementMunicipality map[bagextract.SettlementID]int32,
	postcodeFilter cbsextract.PC6AddressMap,
) map[util.TrieKey]*AddrNode {
	return buildTree(addressMap, settlementMunicipality, func(addrKey bagextract.AddressKey) (util.TrieKey, bool) {
		if postcodeFilter != nil {
			filterKey := cbsextract.CBSAddressKey{Postcode: cbsextract.CBSPostcode(addrKey.Postcode), HouseNumber: int(addrKey.HouseNumber)}
			if _, ok := postcodeFilter[filterKey]; !ok {
				return nil, false
			}
		}
		return cbsextract.CBSPostcode(addrKey.Postcode), true
	})
}

// BuildCBSTree builds a municipality→district→neighbourhood tree using CBS address codes.
// Each address contributes its actual count at all levels (municipality, district, neighbourhood),
// so parent-level tie-breaking uses real address counts rather than buurt counts.
func BuildCBSTree(
	addressMap bagextract.AddressSettlementMap,
	cbsAddressMap cbsextract.PC6AddressMap,
	settlementMunicipality map[bagextract.SettlementID]int32,
) map[util.TrieKey]*AddrNode {
	return buildTree(addressMap, settlementMunicipality, func(addrKey bagextract.AddressKey) (util.TrieKey, bool) {
		areaCode, ok := cbsAddressMap[cbsextract.CBSAddressKey{
			Postcode:    cbsextract.CBSPostcode(addrKey.Postcode),
			HouseNumber: int(addrKey.HouseNumber),
		}]
		return areaCode, ok
	})
}
