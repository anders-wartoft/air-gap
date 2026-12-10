package calibration

import (
	"errors"
	"fmt"
	"math/big"
	"sort"
	"strconv"
	"strings"
)

type observedRun struct {
	values     map[string]int64
	sent       int64
	failed     int64
	throughput float64
}

func (r observedRun) betterThan(other *observedRun) bool {
	if other == nil {
		return true
	}
	// Cross-multiply exactly: large record counts can overflow int64.
	left := new(big.Int).Mul(big.NewInt(r.failed), big.NewInt(other.sent))
	right := new(big.Int).Mul(big.NewInt(other.failed), big.NewInt(r.sent))
	if cmp := left.Cmp(right); cmp != 0 {
		return cmp < 0
	}
	return r.throughput > other.throughput
}

// KafkaMeasurement is one Kafka trial's throughput for a parameter set.
type KafkaMeasurement struct {
	Params map[string]int
	EPS    float64
}

// RateMeasurement is one step of the UDP rate sweep.
type RateMeasurement struct {
	Rate     int
	Achieved float64
	LossFree bool
}

// WorkerMeasurement is one downstream worker count at the recommended rate.
type WorkerMeasurement struct {
	Workers  int
	Achieved float64
	LossFree bool
}

func paramKey(p map[string]int) string {
	keys := sortedKeys(p)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = k + "=" + strconv.Itoa(p[k])
	}
	return strings.Join(parts, ",")
}

func median(v []float64) float64 {
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	n := len(s)
	if n%2 == 1 {
		return s[n/2]
	}
	return (s[n/2-1] + s[n/2]) / 2
}

// SelectKafka takes the median throughput of each parameter set, keeps the
// sets within nearBestPercent of the fastest, and picks the one with the
// smallest values in priority order.
func SelectKafka(ms []KafkaMeasurement, nearBestPercent int, priority []string) (map[string]int, error) {
	if len(ms) == 0 {
		return nil, errors.New("no Kafka measurements")
	}
	type candidate struct {
		params map[string]int
		eps    []float64
	}
	byKey := map[string]*candidate{}
	for _, m := range ms {
		k := paramKey(m.Params)
		if byKey[k] == nil {
			byKey[k] = &candidate{params: m.Params}
		}
		byKey[k].eps = append(byKey[k].eps, m.EPS)
	}
	best := 0.0
	medians := map[string]float64{}
	for k, c := range byKey {
		medians[k] = median(c.eps)
		best = max(best, medians[k])
	}
	if best <= 0 {
		return nil, errors.New("no Kafka parameter set delivered any records")
	}
	threshold := best * float64(100-nearBestPercent) / 100
	var near []map[string]int
	for k, c := range byKey {
		if medians[k] >= threshold {
			near = append(near, c.params)
		}
	}
	order := append([]string(nil), priority...)
	for _, k := range sortedKeys(near[0]) {
		found := false
		for _, p := range priority {
			found = found || p == k
		}
		if !found {
			order = append(order, k)
		}
	}
	sort.Slice(near, func(i, j int) bool {
		for _, k := range order {
			if near[i][k] != near[j][k] {
				return near[i][k] < near[j][k]
			}
		}
		return false
	})
	out := map[string]int{}
	for k, v := range near[0] {
		out[k] = v
	}
	return out, nil
}

// RecommendUDPRate returns the highest loss-free rate before the first lossy
// step, capped at the requested rate and reduced by the safety margin. It
// returns 0 when the first step already lost records.
func RecommendUDPRate(sweep []RateMeasurement, marginPercent int) int {
	best := 0
	for _, m := range sweep {
		if !m.LossFree {
			break
		}
		best = max(best, min(int(m.Achieved), m.Rate))
	}
	return best * (100 - marginPercent) / 100
}

// workerTieTolerance treats loss-free rates within this fraction of each
// other as equal, so measurement noise does not override the tie preference.
const workerTieTolerance = 0.01

// SelectWorkers picks the worker count with the highest loss-free rate,
// breaking ties by preference ("fewer" or "more").
func SelectWorkers(ms []WorkerMeasurement, tie string) (WorkerMeasurement, error) {
	best := 0.0
	for _, m := range ms {
		if m.LossFree {
			best = max(best, m.Achieved)
		}
	}
	var chosen *WorkerMeasurement
	for i := range ms {
		m := &ms[i]
		if !m.LossFree || m.Achieved < best*(1-workerTieTolerance) {
			continue
		}
		if chosen == nil || (tie == "more") == (m.Workers > chosen.Workers) {
			chosen = m
		}
	}
	if chosen == nil {
		return WorkerMeasurement{}, fmt.Errorf("no worker count was loss-free")
	}
	return *chosen, nil
}
