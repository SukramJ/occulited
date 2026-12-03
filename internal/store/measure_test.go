package store

import (
	"bufio"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// wchar is what this process has handed to write calls so far (/proc/self/io), -1 without it.
func wchar() int64 {
	f, err := os.Open("/proc/self/io")
	if err != nil {
		return -1
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if v, ok := strings.CutPrefix(sc.Text(), "wchar: "); ok {
			n, _ := strconv.ParseInt(v, 10, 64)
			return n
		}
	}
	return -1
}

// productionShape is a store shaped like production's (task 196's bbolt stats, task 161's
// harness): history 348 series (100 full, 58 partial, 190 of a few rows), health 7 x 500, system
// 3 x 500, radiowrites 7 x 288, state 1200 entries in 6 groups.
func productionShape(r *rand.Rand, start time.Time) ([]Series, []Entry) {
	val := func(n int) []byte {
		b := make([]byte, n)
		r.Read(b)
		return b
	}
	ring := func(bucket, name string, n int, step time.Duration, size int) Series {
		s := Series{Bucket: bucket, Name: name, Replace: true}
		for i := 0; i < n; i++ {
			s.Rows = append(s.Rows, Row{At: start.Add(time.Duration(i-n) * step), Value: val(size)})
		}
		return s
	}
	var series []Series
	for i := 0; i < 348; i++ {
		n := 3
		switch {
		case i < 100:
			n = DefaultRows
		case i < 158:
			n = 200
		}
		series = append(series, ring("history", fmt.Sprintf("HmIP-RF.000%011d:1.VALUE%d", i, i), n, 5*time.Minute, 12))
	}
	for i := 0; i < 7; i++ {
		series = append(series, ring("health", fmt.Sprintf("iface%d", i), DefaultRows, time.Minute, 24))
		series = append(series, ring("radiowrites", fmt.Sprintf("client%d", i), 288, 5*time.Minute, 16))
	}
	for i := 0; i < 3; i++ {
		series = append(series, ring("system", fmt.Sprintf("sys%d", i), DefaultRows, time.Minute, 24))
	}
	var ents []Entry
	for i := 0; i < 1200; i++ {
		ents = append(ents, Entry{Bucket: "state", Group: fmt.Sprintf("iface%d", i%6), Key: fmt.Sprintf("000%011d:%d\x00STATE", i, i%9), Value: val(40)})
	}
	return series, ents
}

// minuteRound is persistent's per-minute write (task 161's measurement): one row for each health
// series, two system rows, two changed values.
func minuteRound(r *rand.Rand, at time.Time) ([]Series, []Entry) {
	val := func(n int) []byte {
		b := make([]byte, n)
		r.Read(b)
		return b
	}
	var series []Series
	for i := 0; i < 7; i++ {
		series = append(series, Series{Bucket: "health", Name: fmt.Sprintf("iface%d", i), Rows: []Row{{At: at, Value: val(24)}}})
	}
	for i := 0; i < 2; i++ {
		series = append(series, Series{Bucket: "system", Name: fmt.Sprintf("sys%d", i), Rows: []Row{{At: at, Value: val(24)}}})
	}
	ents := []Entry{
		{Bucket: "state", Group: "iface1", Key: fmt.Sprintf("000%011d:%d\x00STATE", 7, 7), Value: val(40)},
		{Bucket: "state", Group: "iface4", Key: fmt.Sprintf("000%011d:%d\x00STATE", 400, 4), Value: val(40)},
	}
	return series, ents
}

// Task 209: what persistent's per-minute round writes on a production-sized store - committed in
// place into the bbolt file (before) and appended to the delta log (after). A measurement, run with
// OCCULITED_MEASURE=1; it prints the figures.
func TestMeasurePersistentRound(t *testing.T) {
	if os.Getenv("OCCULITED_MEASURE") == "" {
		t.Skip("a measurement: OCCULITED_MEASURE=1")
	}
	if wchar() < 0 {
		t.Skip("no /proc/self/io")
	}
	const rounds = 60
	r := rand.New(rand.NewSource(209))
	start := time.Now().Add(-time.Hour)
	series, ents := productionShape(r, start)
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)
	if err := WriteFresh(path, 1, time.Now(), series, ents); err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(path)
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	var in []int64
	for i := 0; i < rounds; i++ {
		s, e := minuteRound(r, start.Add(time.Duration(i)*time.Minute))
		w := wchar()
		if err := db.Write(s, e, DefaultRows); err != nil {
			t.Fatal(err)
		}
		in = append(in, wchar()-w)
	}
	db.Close()
	var deltas []int64
	var size int64
	for i := 0; i < rounds; i++ {
		s, e := minuteRound(r, start.Add(time.Duration(rounds+i)*time.Minute))
		w := wchar()
		if size, err = appendDelta(DeltaPath(path), 1, size, s, e); err != nil {
			t.Fatal(err)
		}
		deltas = append(deltas, wchar()-w)
	}
	avg := func(v []int64) float64 {
		var sum int64
		for _, x := range v[1:] {
			sum += x
		}
		return float64(sum) / float64(len(v)-1)
	}
	t.Logf("store: packed file %d kB", fi.Size()/1024)
	t.Logf("before, bbolt commit in place: %.1f kB per round, %.1f MB per hour", avg(in)/1024, avg(in)*60/1024/1024)
	t.Logf("after, delta append: %.0f bytes per round (record %d bytes on average), %.1f kB per hour", avg(deltas), size/rounds, avg(deltas)*60/1024)
	t.Logf("after, the delta reaches DeltaMax (a full write of %d kB) after %.1f days", fi.Size()/1024, float64(DeltaMax)/(float64(size)/rounds)/60/24)
}
