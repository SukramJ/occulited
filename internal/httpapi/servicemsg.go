package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/hobbyquaker/occulited/internal/devstate"
	"github.com/hobbyquaker/occulited/internal/literpc"
	"github.com/hobbyquaker/occulited/internal/servicemsg"
	"github.com/hobbyquaker/occulited/internal/svcmask"
)

// The service messages (task 75): the count and the list with the device's name and its rooms
// from the metadata store, and a stream that pushes the list to an open Status page whenever it
// changes. Confirming a sticky message is a setValue over lite-rpc, which the store reads back
// (openccu-lite task 82, B-46); a message's since outlives a restart through the state store's lc.

// ServiceMessageView is one message as the page shows it.
type ServiceMessageView struct {
	servicemsg.Message
	// Name and Enums come from the metadata store's device object, where there is one; the page
	// says "<type> <address>" otherwise, as the CCU WebUI does
	Name  string   `json:"name,omitempty"`
	Enums []string `json:"enums,omitempty"`
	// EnumNames are the names of the nodes Enums name, in the same order (occulited B-66: the
	// page showed "roomgarage" for the room "Garage"); a path that no longer resolves gives its
	// last id
	EnumNames []string `json:"enum_names,omitempty"`
	// Image is the device type's small picture at the CCU's URL (occulited task 39), "" when the
	// catalogue has none
	Image string `json:"image,omitempty"`
}

// Suppressions is the suppression of service messages as the system API uses it (occulited task
// 224; internal/svcmask).
type Suppressions interface {
	Masked(iface, channelAddr, dp string) bool
	Entries() []svcmask.Entry
	Own() []string
	Suppress(ctx context.Context, iface, device, channel, key string, untilClear bool) error
	Unsuppress(ctx context.Context, iface, device, channel, key string) error
}

// SuppressedView is one suppression as the page shows it: the entry with the device's name, rooms
// and picture, as a message has them.
type SuppressedView struct {
	svcmask.Entry
	Name      string   `json:"name,omitempty"`
	Enums     []string `json:"enums,omitempty"`
	EnumNames []string `json:"enum_names,omitempty"`
	Image     string   `json:"image,omitempty"`
}

// deviceLook is a device's name, rooms and picture for a message or a suppression.
func (a *SystemAPI) deviceLook(iface, address, typ string) (name string, enums, enumNames []string, image string) {
	if a.DeviceImage != nil && typ != "" {
		image = a.DeviceImage(typ)
	}
	if a.Names != nil {
		if n, e, ok := a.Names(iface + "." + address); ok {
			name, enums = n, e
			for _, x := range e {
				enumNames = append(enumNames, a.enumName(x))
			}
		}
	}
	return name, enums, enumNames, image
}

// serviceMessageView is the view: messages and count are the messages that are shown - a rule
// takes its message out, an interface's own suppression never lets it in - and suppressed lists
// every suppression of either mechanism (task 224).
func (a *SystemAPI) serviceMessageView() map[string]any {
	snap := a.ServiceMessages.List()
	list := make([]ServiceMessageView, 0, len(snap.Messages))
	for _, m := range snap.Messages {
		if a.Suppressions != nil && a.Suppressions.Masked(m.Interface, m.Address+":"+m.Channel, m.Key) {
			continue
		}
		v := ServiceMessageView{Message: m}
		v.Name, v.Enums, v.EnumNames, v.Image = a.deviceLook(m.Interface, m.Address, m.Type)
		list = append(list, v)
	}
	suppressed := []SuppressedView{}
	own := []string{}
	if a.Suppressions != nil {
		own = a.Suppressions.Own()
		for _, e := range a.Suppressions.Entries() {
			v := SuppressedView{Entry: e}
			v.Name, v.Enums, v.EnumNames, v.Image = a.deviceLook(e.Interface, e.Address, e.Type)
			suppressed = append(suppressed, v)
		}
	}
	body := map[string]any{"count": len(list), "messages": list, "swept": snap.Swept, "errors": snap.Errors, "suppressed": suppressed, "suppressed_count": len(suppressed), "own_suppression": own}
	if a.RPC != nil {
		body["feed"] = a.RPC.View()
	}
	return body
}

// enumName is a node's name by its path, or its last id where the store has no name for it.
func (a *SystemAPI) enumName(path string) string {
	if a.NodeName != nil {
		if n, ok := a.NodeName(path); ok && n != "" {
			return n
		}
	}
	return path[strings.LastIndexByte(path, '/')+1:]
}

func (a *SystemAPI) serviceMessages(w http.ResponseWriter, _ *http.Request) {
	if a.ServiceMessages == nil {
		writeJSON(w, http.StatusNotImplemented, apiError{Error: "unsupported", Message: "no service-message store"})
		return
	}
	writeJSON(w, 200, a.serviceMessageView())
}

// suppressRequest is the body of POST /service-messages/suppress and /unsuppress.
type suppressRequest struct {
	Interface string `json:"interface"`
	// Address is the device
	Address string `json:"address"`
	// Channel is the channel's number, "0" when absent; not used with key "*"
	Channel string `json:"channel,omitempty"`
	// Key is the service datapoint, or "*" for every message of the device
	Key string `json:"key"`
	// UntilClear suppresses until the message is gone by itself (suppress only): a rule of the
	// system's on every interface, accepted for a message that is active now
	UntilClear bool `json:"until_clear,omitempty"`
}

// serviceMessagesSuppress is POST /service-messages/suppress: one message of a device or all of
// them, permanently or until the message is gone; the answer is the view afterwards.
func (a *SystemAPI) serviceMessagesSuppress(w http.ResponseWriter, r *http.Request) {
	a.suppression(w, r, true)
}

// serviceMessagesUnsuppress is POST /service-messages/unsuppress: lifts a suppression of either
// mechanism; the answer is the view afterwards.
func (a *SystemAPI) serviceMessagesUnsuppress(w http.ResponseWriter, r *http.Request) {
	a.suppression(w, r, false)
}

func (a *SystemAPI) suppression(w http.ResponseWriter, r *http.Request, on bool) {
	if a.ServiceMessages == nil || a.Suppressions == nil {
		writeJSON(w, http.StatusNotImplemented, apiError{Error: "unsupported", Message: "no service-message store"})
		return
	}
	var req suppressRequest
	if err := readJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Error: "bad-request", Message: err.Error()})
		return
	}
	if req.Interface == "" || req.Address == "" || req.Key == "" || strings.Contains(req.Address, ":") {
		writeJSON(w, http.StatusBadRequest, apiError{Error: "bad-request", Message: "interface, address (the device) and key are required"})
		return
	}
	var err error
	if on {
		err = a.Suppressions.Suppress(r.Context(), req.Interface, req.Address, req.Channel, req.Key, req.UntilClear)
	} else {
		err = a.Suppressions.Unsuppress(r.Context(), req.Interface, req.Address, req.Channel, req.Key)
	}
	var f *literpc.Fault
	switch {
	case err == nil:
		ServiceMessageWatchers.Changed()
		writeJSON(w, 200, a.serviceMessageView())
	case errors.Is(err, svcmask.ErrUnknownDevice):
		writeJSON(w, http.StatusNotFound, apiError{Error: "unknown-device", Message: err.Error()})
	case errors.Is(err, svcmask.ErrNotService), errors.Is(err, svcmask.ErrSticky):
		writeJSON(w, http.StatusBadRequest, apiError{Error: "not-a-service-message", Message: err.Error()})
	case errors.Is(err, svcmask.ErrNotActive):
		writeJSON(w, http.StatusConflict, apiError{Error: "not-active", Message: err.Error()})
	case errors.Is(err, literpc.ErrDown):
		writeJSON(w, http.StatusServiceUnavailable, apiError{Error: "down", Message: err.Error()})
	case errors.As(err, &f):
		writeJSON(w, http.StatusBadGateway, apiError{Error: "interface-fault", Message: fmt.Sprintf("%s answered fault %d: %s", req.Interface, f.Code, f.Message)})
	default:
		writeErr(w, err)
	}
}

// maskState takes the suppressed service messages out of the bulk read's entries (task 224): a
// masked datapoint carries the value without the message, as lite-rpc's getValue answers it.
func (a *SystemAPI) maskState(entries []devstate.Entry) {
	if a.Suppressions == nil {
		return
	}
	for i := range entries {
		e := &entries[i]
		if servicemsg.Active(e.Value) && a.Suppressions.Masked(e.Interface, e.Address, e.Datapoint) {
			e.Value = svcmask.Quiet(e.Value)
		}
	}
}

// serviceMessageWatchers fans the store's OnChange out to the open streams.
type serviceMessageWatchers struct {
	mu   sync.Mutex
	subs map[chan struct{}]struct{}
}

func (s *serviceMessageWatchers) Changed() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for ch := range s.subs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func (s *serviceMessageWatchers) add() chan struct{} {
	ch := make(chan struct{}, 1)
	s.mu.Lock()
	if s.subs == nil {
		s.subs = map[chan struct{}]struct{}{}
	}
	s.subs[ch] = struct{}{}
	s.mu.Unlock()
	return ch
}

func (s *serviceMessageWatchers) remove(ch chan struct{}) {
	s.mu.Lock()
	delete(s.subs, ch)
	s.mu.Unlock()
}

// ServiceMessageWatchers is what the store's OnChange should call; the streams hang off it.
var ServiceMessageWatchers = &serviceMessageWatchers{}

// serviceMessagesStream sends the whole view as one SSE event: at once, on every change, and
// a comment every 30 s so the connection is known to be alive.
func (a *SystemAPI) serviceMessagesStream(w http.ResponseWriter, r *http.Request) {
	if a.ServiceMessages == nil {
		writeJSON(w, http.StatusNotImplemented, apiError{Error: "unsupported", Message: "no service-message store"})
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, fmt.Errorf("streaming unsupported"))
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(200)
	ch := ServiceMessageWatchers.add()
	defer ServiceMessageWatchers.remove(ch)
	send := func() {
		b, _ := json.Marshal(a.serviceMessageView())
		fmt.Fprintf(w, "event: messages\ndata: %s\n\n", b)
		flusher.Flush()
	}
	send()
	heartbeat := time.NewTicker(30 * time.Second)
	defer heartbeat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ch:
			send()
		case <-heartbeat.C:
			fmt.Fprint(w, ": ping\n\n")
			flusher.Flush()
		}
	}
}
