package httpapi

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hobbyquaker/occulited/internal/store"
)

type historyStore struct {
	radio, system bool
	calls         int
	setErr, swErr error
}

func (s *historyStore) Status() store.Status {
	return store.Status{RadioHistory: s.radio, SystemHistory: s.system}
}
func (s *historyStore) Set(string, string, string) error { return s.setErr }
func (s *historyStore) SetHistories(radio, system *bool) error {
	s.calls++
	if s.swErr != nil {
		return s.swErr
	}
	if radio != nil {
		s.radio = *radio
	}
	if system != nil {
		s.system = *system
	}
	return nil
}

// occulited task 196: PUT /datastore takes radio_history and system_history beside the mode;
// absent leaves each as it is.
func TestDataStorePutHistorySwitches(t *testing.T) {
	put := func(a *SystemAPI, body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		a.dataStorePut(w, httptest.NewRequest(http.MethodPut, "/datastore", strings.NewReader(body)))
		return w
	}
	hs := &historyStore{radio: true, system: true}
	a := &SystemAPI{DataStore: hs}
	if w := put(a, `{"mode":"","sync_interval":"","location":""}`); w.Code != 200 || hs.calls != 0 {
		t.Errorf("absent: %d calls %d", w.Code, hs.calls)
	}
	if w := put(a, `{"radio_history":false}`); w.Code != 200 || hs.radio || !hs.system || !strings.Contains(w.Body.String(), `"radio_history":false`) {
		t.Errorf("radio off: %d %s", w.Code, w.Body)
	}
	if w := put(a, `{"system_history":false}`); w.Code != 200 || hs.radio || hs.system {
		t.Errorf("system off: %d", w.Code)
	}
	if w := put(a, `{"radio_history":true,"system_history":true}`); w.Code != 200 || !hs.radio || !hs.system {
		t.Errorf("on: %d", w.Code)
	}
	hs.swErr = errors.New("disk")
	if w := put(a, `{"radio_history":false}`); w.Code != 500 {
		t.Errorf("failed save: %d", w.Code)
	}
	hs.swErr, hs.setErr = nil, errors.New("bad mode")
	calls := hs.calls
	if w := put(a, `{"mode":"x","system_history":false}`); w.Code != 422 || hs.calls != calls {
		t.Errorf("invalid mode: %d calls %d", w.Code, hs.calls-calls)
	}
}
