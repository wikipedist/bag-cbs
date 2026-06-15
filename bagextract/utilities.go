package bagextract

import "slices"

// PublicSpacesMap maps PublicSpaceID to the active PublicSpace at a given query date.
type PublicSpacesMap map[PublicSpaceID]PublicSpace

// AccommodationsMap maps AddressID to the union of BuildingPurpose flags for all active accommodations.
type AccommodationsMap map[AddressID]BuildingPurpose

// AddressSettlement pairs an address with its resolved settlement(s) and building purposes at a query date.
type AddressSettlement struct {
	Address       Address
	SettlementIDs []SettlementID
	Purposes      BuildingPurpose
}

// bisectLeft returns the first index i in dates such that dates[i] >= d.
func bisectLeft(dates []BAGDate, d BAGDate) int {
	i, _ := slices.BinarySearch(dates, d)
	return i
}

// dateRange returns the [startIndex, endIndex) slice bounds for items active over [startDate, endDate).
func dateRange(dates []BAGDate, startDate, endDate BAGDate, dateCount int) (int, int) {
	startIndex := bisectLeft(dates, startDate)
	endIndex := dateCount
	if endDate != 0 {
		endIndex = bisectLeft(dates, endDate)
	}
	return startIndex, endIndex
}

// MapPublicSpacesForDates builds one PublicSpacesMap per date with a single pass over spaces.
// dates must be sorted ascending.
func MapPublicSpacesForDates(spaces []PublicSpace, dates []BAGDate) []PublicSpacesMap {
	dateCount := len(dates)
	results := make([]PublicSpacesMap, dateCount)
	for i := range results {
		results[i] = make(PublicSpacesMap)
	}
	for _, space := range spaces {
		if space.Status != NamingIssued {
			continue
		}
		startIndex, endIndex := dateRange(dates, space.StartDate, space.EndDate, dateCount)
		for i := startIndex; i < endIndex; i++ {
			results[i][space.ID] = space
		}
	}
	return results
}

// MapAccommodationsForDates builds one AccommodationsMap per date with a single pass over accommodations.
// dates must be sorted ascending.
func MapAccommodationsForDates(accommodations []Accommodation, dates []BAGDate) []AccommodationsMap {
	dateCount := len(dates)
	results := make([]AccommodationsMap, dateCount)
	for i := range results {
		results[i] = make(AccommodationsMap)
	}
	for _, accommodation := range accommodations {
		// Out-of-use and under-renovation are still part of the housing stock; only
		// formally revoked / never-realised / incorrectly-registered objects are excluded.
		switch accommodation.Status {
		case AccommodationInUse, AccommodationInUseNotMeasured, AccommodationOutOfUse, AccommodationUnderRenovation:
		default:
			continue
		}
		startIndex, endIndex := dateRange(dates, accommodation.StartDate, accommodation.EndDate, dateCount)
		for i := startIndex; i < endIndex; i++ {
			results[i][accommodation.AddressID] |= accommodation.Purposes
		}
	}
	return results
}

func gatherSettlements(publicSpaceIDs []PublicSpaceID, publicSpaceMap PublicSpacesMap) []SettlementID {
	uniqueSettlementIDs := make(map[SettlementID]struct{}, len(publicSpaceIDs))
	for _, id := range publicSpaceIDs {
		if space, ok := publicSpaceMap[id]; ok && space.SettlementID != 0 {
			uniqueSettlementIDs[space.SettlementID] = struct{}{}
		}
	}
	settlementIDs := make([]SettlementID, 0, len(uniqueSettlementIDs))
	for id := range uniqueSettlementIDs {
		settlementIDs = append(settlementIDs, id)
	}
	return settlementIDs
}

// GatherBAGAddressesForDates maps addresses to their settlements for each query date.
// dates must be sorted ascending.
func GatherBAGAddressesForDates(
	addresses []Address,
	publicSpaceMaps []PublicSpacesMap,
	accommodationMaps []AccommodationsMap,
	dates []BAGDate,
) [][]AddressSettlement {
	dateCount := len(dates)
	results := make([][]AddressSettlement, dateCount)
	for _, address := range addresses {
		if address.Status != NamingIssued {
			continue
		}
		// For an explicit SettlementID, all dates share the same one-element slice;
		// downstream readers never mutate SettlementIDs, so sharing is safe.
		var fixedSettlementIDs []SettlementID
		if address.SettlementID != 0 {
			fixedSettlementIDs = []SettlementID{address.SettlementID}
		}
		startIndex, endIndex := dateRange(dates, address.StartDate, address.EndDate, dateCount)
		for i := startIndex; i < endIndex; i++ {
			settlementIDs := fixedSettlementIDs
			if settlementIDs == nil {
				settlementIDs = gatherSettlements(address.PublicSpaceIDs, publicSpaceMaps[i])
			}
			results[i] = append(results[i], AddressSettlement{
				Address:       address,
				SettlementIDs: settlementIDs,
				Purposes:      accommodationMaps[i][address.ID],
			})
		}
	}
	return results
}
