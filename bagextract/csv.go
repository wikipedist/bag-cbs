package bagextract

import (
	"cmp"
	"encoding/csv"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"bag/util"
)

// WriteSettlementsCSV writes settlement_id, name, municipality for active settlements at date.
func WriteSettlementsCSV(settlements []Settlement, refs []SettlementMunicipalityRef, date BAGDate, path string) error {
	municipalityBySettlement := make(map[SettlementID]int32)
	for _, ref := range refs {
		if date >= ref.StartDate && (ref.EndDate == 0 || date < ref.EndDate) {
			municipalityBySettlement[ref.SettlementID] = ref.MunicipalityID
		}
	}

	// Deduplicate: the LVC XML contains multiple voorkomen per settlement ID (one per lifecycle event).
	// For each settlement, find the voorkomen with the highest StartDate that is active at date
	// (regardless of status), then include the settlement only if that authoritative voorkomen is designated.
	// This correctly handles settlements that were revoked after a merge (their revoked voorkomen
	// supersedes any earlier designated voorkomen even when eindGeldigheid is missing on the old record).
	activeByID := make(map[SettlementID]Settlement)
	for _, settlement := range settlements {
		if date < settlement.StartDate || (settlement.EndDate != 0 && date >= settlement.EndDate) {
			continue
		}
		if prev, ok := activeByID[settlement.ID]; !ok || settlement.StartDate > prev.StartDate {
			activeByID[settlement.ID] = settlement
		}
	}
	for id, settlement := range activeByID {
		if settlement.Status != SettlementDesignated {
			delete(activeByID, id)
		}
	}

	ids := make([]SettlementID, 0, len(activeByID))
	for id := range activeByID {
		ids = append(ids, id)
	}
	slices.Sort(ids)

	return util.WriteCSV(path, func(w *csv.Writer) {
		_ = w.Write([]string{"settlement_id", "name", "municipality"})
		for _, id := range ids {
			settlement := activeByID[id]
			munStr := ""
			if municipalityID, ok := municipalityBySettlement[settlement.ID]; ok {
				munStr = strconv.Itoa(int(municipalityID))
			}
			_ = w.Write([]string{strconv.Itoa(int(settlement.ID)), settlement.Name, munStr})
		}
	})
}

// ReadSettlementsCSV reads a settlements CSV written by WriteSettlementsCSV.
func ReadSettlementsCSV(path string) (SettlementInfoMap, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	csvReader := csv.NewReader(file)
	_, _ = csvReader.Read() // skip header
	result := make(SettlementInfoMap)
	for {
		row, err := csvReader.Read()
		if err != nil {
			break
		}
		if len(row) < 3 {
			continue
		}
		settlementID, err := strconv.ParseInt(row[0], 10, 32)
		if err != nil {
			continue
		}
		munID := int32(-1)
		if row[2] != "" {
			if municipalityID, err := strconv.ParseInt(row[2], 10, 32); err == nil {
				munID = int32(municipalityID)
			}
		}
		result[SettlementID(settlementID)] = SettlementInfo{Name: row[1], MunicipalityID: munID}
	}
	return result, nil
}

// SortAddressSettlements sorts entries by postcode then house number/letter/addition.
func SortAddressSettlements(entries []AddressSettlement) {
	slices.SortFunc(entries, func(x, y AddressSettlement) int {
		a, b := x.Address, y.Address
		return cmp.Or(
			cmp.Compare(a.Postcode.Digits, b.Postcode.Digits),
			cmp.Compare(a.Postcode.Letters, b.Postcode.Letters),
			cmp.Compare(a.House.Number, b.House.Number),
			cmp.Compare(a.House.Letter, b.House.Letter),
			cmp.Compare(a.House.Addition, b.House.Addition),
		)
	})
}

// WriteAddressMapCSV writes the postcode→settlement address-map CSV.
// Only entries with exactly one resolved settlement ID are written.
func WriteAddressMapCSV(entries []AddressSettlement, path string) error {
	var unresolved, ambiguous int
	err := util.WriteCSV(path, func(w *csv.Writer) {
		_ = w.Write([]string{"postcode", "housenumber", "housenumber_variant", "settlement_id", "purpose", "address_id"})
		for _, entry := range entries {
			if len(entry.SettlementIDs) != 1 {
				if len(entry.SettlementIDs) == 0 {
					unresolved++
				} else {
					ambiguous++
				}
				continue
			}
			address := entry.Address
			purposeStr := strings.Join(entry.Purposes.Names(), " ")
			if purposeStr == "" {
				purposeStr = "NONE"
			}
			_ = w.Write([]string{
				address.Postcode.String(),
				strconv.Itoa(int(address.House.Number)),
				address.House.VariantStr(),
				strconv.Itoa(int(entry.SettlementIDs[0])),
				purposeStr,
				fmt.Sprintf("%016d", address.ID),
			})
		}
	})
	if err != nil {
		return err
	}
	if unresolved > 0 {
		fmt.Printf("Skipped %d unresolved entries (no settlement) for %s\n", unresolved, path)
	}
	if ambiguous > 0 {
		fmt.Printf("Skipped %d ambiguous entries (multiple settlements) for %s\n", ambiguous, path)
	}
	return nil
}

// ReadAddressMapCSV reads a postcode→settlement address-map CSV into an AddressSettlementMap.
func ReadAddressMapCSV(path string) (AddressSettlementMap, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	csvReader := csv.NewReader(file)
	_, _ = csvReader.Read() // skip header
	result := make(AddressSettlementMap)
	for {
		row, err := csvReader.Read()
		if err != nil {
			break
		}
		if len(row) < 4 {
			continue
		}
		houseNumber, err := strconv.ParseUint(row[1], 10, 32)
		if err != nil {
			continue
		}
		settlementID, err := strconv.ParseInt(row[3], 10, 32)
		if err != nil {
			continue
		}
		key := AddressKey{Postcode: row[0], HouseNumber: uint32(houseNumber)}
		if _, ok := result[key]; !ok {
			result[key] = make(map[SettlementID]struct{})
		}
		result[key][SettlementID(settlementID)] = struct{}{}
	}
	return result, nil
}

// WriteAddressCountCSV writes postcode×settlement address-count rows.
// Addresses with multiple settlements are counted once per settlement.
func WriteAddressCountCSV(entries []AddressSettlement, path string) error {
	type countKey struct {
		postcode     string
		settlementID int32
	}
	counts := make(map[countKey]int)
	for _, entry := range entries {
		postcode := entry.Address.Postcode.String()
		for _, settlementID := range entry.SettlementIDs {
			counts[countKey{postcode, int32(settlementID)}]++
		}
	}

	keys := make([]countKey, 0, len(counts))
	for key := range counts {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b countKey) int {
		return cmp.Or(cmp.Compare(a.postcode, b.postcode), cmp.Compare(a.settlementID, b.settlementID))
	})

	return util.WriteCSV(path, func(w *csv.Writer) {
		_ = w.Write([]string{"postcode", "settlement_id", "address_count"})
		for _, key := range keys {
			_ = w.Write([]string{key.postcode, strconv.Itoa(int(key.settlementID)), strconv.Itoa(counts[key])})
		}
	})
}

// WriteHousingStatsCSV writes per-settlement building purpose counts.
// Only entries with exactly one settlement and at least one purpose are counted.
func WriteHousingStatsCSV(entries []AddressSettlement, path string) error {
	purposeCount := len(AllPurposes)
	counts := make(map[SettlementID][]int)

	for _, entry := range entries {
		if len(entry.SettlementIDs) != 1 || entry.Purposes == PurposeNone {
			continue
		}
		settlementID := entry.SettlementIDs[0]
		if _, ok := counts[settlementID]; !ok {
			counts[settlementID] = make([]int, purposeCount)
		}
		row := counts[settlementID]
		for j, p := range AllPurposes {
			if entry.Purposes&p.Flag != 0 {
				row[j]++
			}
		}
	}

	settlementIDs := make([]SettlementID, 0, len(counts))
	for settlementID := range counts {
		settlementIDs = append(settlementIDs, settlementID)
	}
	slices.Sort(settlementIDs)

	header := make([]string, 0, 2+purposeCount)
	header = append(header, "settlement_id")
	for _, p := range AllPurposes {
		header = append(header, p.Name)
	}
	header = append(header, "total")

	return util.WriteCSV(path, func(w *csv.Writer) {
		_ = w.Write(header)
		for _, settlementID := range settlementIDs {
			row := counts[settlementID]
			cols := make([]string, 0, 2+purposeCount)
			cols = append(cols, strconv.Itoa(int(settlementID)))
			total := 0
			for _, count := range row {
				cols = append(cols, strconv.Itoa(count))
				total += count
			}
			cols = append(cols, strconv.Itoa(total))
			_ = w.Write(cols)
		}
	})
}

// LoadHousingStats reads the residential count per settlement from the August
// housing-stats CSV (matching the snapshot month cbs_tool uses for everything else).
func LoadHousingStats(dir string, year int) map[SettlementID]int {
	path := filepath.Join(dir, fmt.Sprintf("bag_%d_08_settlement_housing_stats.csv", year))
	file, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer file.Close()
	csvReader := csv.NewReader(file)
	header, _ := csvReader.Read()
	residentialColumn := util.ColIndex(header, "residential")
	result := make(map[SettlementID]int)
	for {
		row, err := csvReader.Read()
		if err != nil {
			break
		}
		if residentialColumn < 0 || len(row) <= residentialColumn {
			continue
		}
		settlementID, err := strconv.ParseInt(row[0], 10, 32)
		if err != nil {
			continue
		}
		residentialCount, err := strconv.Atoi(row[residentialColumn])
		if err != nil {
			continue
		}
		result[SettlementID(settlementID)] = residentialCount
	}
	return result
}
