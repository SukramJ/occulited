package devstate

import (
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"
)

// occulited B-110: the Control page never reads a BidCos channel's VALUES by itself, so every
// datapoint a tile draws has to be one the store keeps - or a BidCos tile stays blank until the
// device happens to send that very datapoint. The UI's own tables are the source: the widget
// table's state keys and the reading fallback (ui/src/lib/app/channels.ts), the sheet's readings
// (Sheet.svelte), and the values the tile code reads beside its state key.
func TestEveryTileDatapointIsTracked(t *testing.T) {
	channels := readUI(t, "../../ui/src/lib/app/channels.ts")
	sheet := readUI(t, "../../ui/src/lib/app/Sheet.svelte")

	var keys []string
	// the widget table: {kind: /…/, widget: '…', state: 'A|B|C', …}
	for _, m := range regexp.MustCompile(`state: '([A-Z_0-9|]+)'`).FindAllStringSubmatch(channels, -1) {
		keys = append(keys, strings.Split(m[1], "|")...)
	}
	// the reading fallback of classify: first('ACTUAL_TEMPERATURE|…', desc)
	fallback := regexp.MustCompile(`const reading = first\('([A-Z_0-9|]+)', desc\)`).FindStringSubmatch(channels)
	if fallback == nil {
		t.Fatal("classify's reading fallback not found in channels.ts")
	}
	keys = append(keys, strings.Split(fallback[1], "|")...)
	// the sheet's readings: {key: 'POWER', label: …}
	readings := regexp.MustCompile(`\{key: '([A-Z_0-9]+)', label:`).FindAllStringSubmatch(sheet, -1)
	if len(readings) < 10 {
		t.Fatalf("Sheet.svelte READINGS not found (%d entries)", len(readings))
	}
	for _, m := range readings {
		keys = append(keys, m[1])
	}
	// what the tile code reads beside the state key (thermoParts, valvePercent, the mode badge, the
	// boost, the water and rain icons)
	keys = append(keys,
		"ACTUAL_TEMPERATURE", "HUMIDITY", "ACTUAL_HUMIDITY", "VALVE_STATE", "VALVE_LEVEL", "WINDOW_STATE", "WINDOW_OPEN",
		"SET_POINT_MODE", "CONTROL_MODE", "BOOST_MODE", "BOOST_TIME", "BOOST_STATE",
		"RAINING",
	)
	// the water detector's icon (stateicons.ts readingIcon: const wet = [...]), read from the source so the two cannot
	// drift apart again (occulited B-192: the list said ALARM_STATE, the HmIP-SWD reports ALARMSTATE)
	keys = append(keys, waterIconKeys(t)...)
	if len(keys) < 30 {
		t.Fatalf("only %d tile datapoints found: the UI's tables moved", len(keys))
	}
	for _, k := range keys {
		if k == "" {
			continue
		}
		if !Tracked(k) {
			t.Errorf("the tile datapoint %s is not in the store's set (keys.go): a BidCos tile drawing it stays blank", k)
		}
	}
}

// waterIconKeys are the datapoints the reading tile's water icon lights on (stateicons.ts readingIcon).
func waterIconKeys(t *testing.T) []string {
	t.Helper()
	m := regexp.MustCompile(`const wet = \[([^\]]+)\]`).FindStringSubmatch(readUI(t, "../../ui/src/lib/app/stateicons.ts"))
	if m == nil {
		t.Fatal("the water icon's list (const wet = [...]) not found in stateicons.ts")
	}
	var keys []string
	for _, q := range regexp.MustCompile(`'([A-Z_0-9]+)'`).FindAllStringSubmatch(m[1], -1) {
		keys = append(keys, q[1])
	}
	if len(keys) < 3 {
		t.Fatalf("the water icon's list has %d names: %v", len(keys), keys)
	}
	return keys
}

// occulited B-192: the HmIP-SWD's water detection channel (its VALUES description as hmipserver 1.0.2 reports it, from
// hm-simulator's data/paramset-descriptions.json) is a readings tile: a reading kind (WATER_DETECTION_TRANSMITTER)
// without the table's keys, so the tile shows ALARMSTATE and the sheet all three - each carries a CONTROL. The store
// keeps every one of them, and the icon's list names only datapoints a water detector has.
func TestTheWaterDetectorsDatapointsAreTracked(t *testing.T) {
	swd := map[string]string{
		"ALARMSTATE":          "WATER_DETECTION_TRANSMITTER.ALARMSTATE",
		"MOISTURE_DETECTED":   "WATER_DETECTION_TRANSMITTER.MOISTURE_DETECTED",
		"WATERLEVEL_DETECTED": "WATER_DETECTION_TRANSMITTER.WATERLEVEL_DETECTED",
	}
	for k := range swd {
		if !Tracked(k) {
			t.Errorf("the HmIP-SWD reports %s, the store does not keep it (keys.go): a restart loses the water alarm", k)
		}
	}
	for _, k := range waterIconKeys(t) {
		if _, ok := swd[k]; !ok {
			t.Errorf("the water icon lights on %s, which no water detector reports (the HmIP-SWD has ALARMSTATE, MOISTURE_DETECTED, WATERLEVEL_DETECTED)", k)
		}
	}
	if Tracked("ALARM_STATE") {
		t.Error("ALARM_STATE is no device's datapoint (B-192): the HmIP-SWD's is ALARMSTATE")
	}
}

func readUI(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("the UI source is part of this test: %v", err)
	}
	return string(b)
}

// occulited task 202: the generic readings tile shows a channel's values without a CONTROL; on BidCos (every homebrew
// device) only what the store keeps (B-110). Every value the tile can show of the homebrew devices' descriptions
// (ui/test/fixtures/hb-channel-descriptions.json, from OpenCCU-Base#414) is kept: by name or by the HB_ prefix. The
// rule mirrors readingKeys in ui/src/lib/app/channels.ts.
func TestEveryHomebrewReadingIsTracked(t *testing.T) {
	b, err := os.ReadFile("../../ui/test/fixtures/hb-channel-descriptions.json")
	if err != nil {
		t.Fatal(err)
	}
	var fx struct {
		Channels []struct {
			Device string `json:"device"`
			Desc   map[string]struct {
				Control    string `json:"CONTROL"`
				Operations int    `json:"OPERATIONS"`
				Type       string `json:"TYPE"`
				Flags      *int   `json:"FLAGS"`
			} `json:"desc"`
		} `json:"channels"`
	}
	if err := json.Unmarshal(b, &fx); err != nil {
		t.Fatal(err)
	}
	notAReading := map[string]bool{"INSTALL_TEST": true, "RSSI_DEVICE": true, "RSSI_PEER": true, "AES_KEY": true, "INHIBIT": true, "WORKING": true,
		"PROCESS": true, "DIRECTION": true, "ACTIVITY_STATE": true, "ON_TIME": true, "RAMP_TIME": true, "OPERATING_VOLTAGE_STATUS": true, "STICKY_SABOTAGE": true}
	n := 0
	for _, c := range fx.Channels {
		for k, dp := range c.Desc {
			switch dp.Type {
			case "FLOAT", "INTEGER", "BOOL", "ENUM":
			default:
				continue
			}
			if dp.Operations&5 == 0 || (dp.Control != "" && dp.Control != "NONE") || notAReading[k] {
				continue
			}
			if dp.Flags != nil && (*dp.Flags&1 == 0 || *dp.Flags&2 != 0) {
				continue
			}
			n++
			if !Tracked(k) {
				t.Errorf("%s of %s is a reading the tile shows but the store does not keep (keys.go)", k, c.Device)
			}
		}
	}
	if n < 50 {
		t.Fatalf("only %d readings found: the fixture moved", n)
	}
}
