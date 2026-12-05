package priv

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// panicOps reaches nothing: every method of the embedded nil Ops panics, so a request that gets
// past the boundary shows as "reached".
type panicOps struct{ Ops }

// occulited task 220: the five operations added since 1.1.0-dev.6 that took unused request
// fields now refuse them like the others, before anything is done. Every field of request that is
// not the operation's own is set in turn; each must be refused with "nothing else", and the
// request with its own fields only must get past that check.
func TestUnusedFieldsRefused(t *testing.T) {
	cases := []struct {
		op   string
		own  []string
		base request
	}{
		{opAddonDeviceData, []string{"Name", "Path", "Src"}, request{Name: "hb-devices", Path: "/", Src: "/usr/local/tmp/x"}},
		{opAddonProfile, []string{"Path", "Dir", "Target", "Recursive"}, request{Path: "/usr/local/etc/profile.d/addon-x.sh", Dir: "/usr/local/addons/x", Target: "/usr/local/addons/x/bin", Recursive: true}},
		{opAddonHomeRemoveAll, []string{"Path"}, request{Path: "/usr/local/addons/x"}},
		{opAddonUserRemove, []string{"Path", "GroupFile", "Name", "UID"}, request{Path: "/etc/passwd", GroupFile: "/etc/group", Name: "addon-x", UID: 5000}},
		{opAddonRuntimeRemove, []string{"Name"}, request{Name: "x"}},
	}
	srv := &Server{Policy: DefaultPolicy(t.TempDir(), "/usr/local/etc/occulite"), Ops: panicOps{}}
	call := func(req request) (res response) {
		defer func() {
			if r := recover(); r != nil {
				res = response{Error: fmt.Sprint("reached: ", r)}
			}
		}()
		return srv.do(context.Background(), req)
	}
	rt := reflect.TypeOf(request{})
	for _, c := range cases {
		own := map[string]bool{"Op": true}
		for _, f := range c.own {
			if _, ok := rt.FieldByName(f); !ok {
				t.Fatalf("%s: request has no field %s", c.op, f)
			}
			own[f] = true
		}
		base := c.base
		base.Op = c.op
		if res := call(base); strings.Contains(res.Error, "nothing else") {
			t.Errorf("%s: its own fields refused: %+v", c.op, res)
		}
		for i := 0; i < rt.NumField(); i++ {
			f := rt.Field(i)
			if own[f.Name] {
				continue
			}
			t.Run(c.op+"/"+f.Name, func(t *testing.T) {
				req := base
				setNonZero(t, reflect.ValueOf(&req).Elem().Field(i))
				if res := call(req); res.OK || !strings.Contains(res.Error, "nothing else") {
					t.Errorf("not refused at the boundary: %+v", res)
				}
			})
		}
	}
}

// setNonZero gives a field of request a value that is not its zero value.
func setNonZero(t *testing.T, v reflect.Value) {
	t.Helper()
	switch v.Kind() {
	case reflect.String:
		v.SetString("x")
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int64, reflect.Int32:
		v.SetInt(1)
	case reflect.Uint, reflect.Uint64, reflect.Uint32:
		v.SetUint(1)
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
	default:
		t.Fatalf("no non-zero value for %s", v.Type())
	}
}
