package ranking

import (
	"cmp"
	"fmt"
	"slices"
)

const (
	MaxCandidates = 100
	MaxWireBytes  = 256 << 10
)

type Feature struct {
	ID              string
	SharedInterests uint32
	SameCity        bool
	CityActivity    *uint32
}

// Order returns a new slice and leaves the caller's features unchanged.
func Order(features []Feature) []string {
	scored := slices.Clone(features)
	slices.SortFunc(scored, compare)
	ids := make([]string, len(scored))
	for index, feature := range scored {
		ids[index] = feature.ID
	}
	return ids
}

func compare(left, right Feature) int {
	if shared := cmp.Compare(right.SharedInterests, left.SharedInterests); shared != 0 {
		return shared
	}
	if left.SameCity != right.SameCity {
		if left.SameCity {
			return -1
		}
		return 1
	}
	if city := cmp.Compare(activity(right), activity(left)); city != 0 {
		return city
	}
	return cmp.Compare(left.ID, right.ID)
}

func activity(feature Feature) uint32 {
	if feature.CityActivity == nil {
		return 0
	}
	return *feature.CityActivity
}

func ValidateOrder(features []Feature, ids []string) error {
	if len(ids) != len(features) {
		return fmt.Errorf("ranking returned %d IDs for %d candidates", len(ids), len(features))
	}
	pending := make(map[string]struct{}, len(features))
	for _, feature := range features {
		pending[feature.ID] = struct{}{}
	}
	for _, id := range ids {
		if _, ok := pending[id]; !ok {
			return fmt.Errorf("ranking returned unknown or repeated ID %q", id)
		}
		delete(pending, id)
	}
	return nil
}
