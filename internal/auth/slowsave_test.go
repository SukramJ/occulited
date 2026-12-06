package auth

import (
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// slowSync holds the next fsync of a users.json file until release is closed; entered says it
// has begun. Other files sync at once.
func slowSync(t *testing.T) (entered chan struct{}, release chan struct{}) {
	t.Helper()
	entered, release = make(chan struct{}), make(chan struct{})
	var once sync.Once
	old := syncFile
	syncFile = func(f *os.File) error {
		held := false
		if strings.Contains(f.Name(), "users.json") {
			once.Do(func() { held = true })
		}
		if held {
			close(entered)
			<-release
		}
		return f.Sync()
	}
	t.Cleanup(func() { syncFile = old })
	return entered, release
}

// occulited B-147: a durable save of users.json lets go of the store's lock while the file
// syncs - during a large backup that took minutes. A login, a token check, another change go on
// meanwhile; nothing is lost and no older state replaces a newer one.
func TestSlowSaveDoesNotHoldTheLock(t *testing.T) {
	cases := []struct {
		name string
		// during runs while the first save's fsync is held, against the store and a second
		// store on the same file (another writer: the console)
		during func(t *testing.T, s, console *Store)
		tokens string // the tokens in users.json at the end
		users  int
	}{
		{"a login and a token check", func(t *testing.T, s, _ *Store) {
			sess, err := s.Login("admin", "secret123", "192.0.2.1", "test")
			if err != nil || s.Validate(sess.ID) == nil {
				t.Fatalf("login during the save: %v", err)
			}
		}, "first", 1},
		{"a later save of this store", func(t *testing.T, s, _ *Store) {
			if _, err := s.CreateToken("second", asRole(RoleUser)); err != nil {
				t.Fatal(err)
			}
		}, "first,second", 1},
		{"another writer", func(t *testing.T, _, console *Store) {
			if err := console.CreateUser("carol", "carolsecret1", RoleUser, false); err != nil {
				t.Fatal(err)
			}
		}, "first", 2},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			s, _ := Open(dir, Options{})
			if err := s.Setup("admin", "secret123"); err != nil {
				t.Fatal(err)
			}
			console, _ := Open(dir, Options{})
			entered, release := slowSync(t)
			done := make(chan error, 1)
			go func() {
				_, err := s.CreateToken("first", asRole(RoleUser))
				done <- err
			}()
			<-entered
			finished := make(chan struct{})
			go func() {
				defer close(finished)
				c.during(t, s, console)
			}()
			select {
			case <-finished:
			case <-time.After(5 * time.Second):
				t.Fatal("blocked behind the save's fsync")
			}
			select {
			case err := <-done:
				t.Fatalf("the first save returned before its fsync: %v", err)
			default:
			}
			close(release)
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			fresh, err := Open(dir, Options{})
			if err != nil {
				t.Fatal(err)
			}
			if got := tokenNames(fresh); got != c.tokens {
				t.Errorf("tokens on the disk %q, want %q", got, c.tokens)
			}
			if got := len(fresh.Users()); got != c.users {
				t.Errorf("%d users on the disk, want %d", got, c.users)
			}
			if got := tokenNames(s); got != c.tokens {
				t.Errorf("tokens in the store %q, want %q", got, c.tokens)
			}
			left, _ := os.ReadDir(dir)
			for _, e := range left {
				if strings.HasSuffix(e.Name(), ".tmp") {
					t.Errorf("temporary file left: %s", e.Name())
				}
			}
		})
	}
}

// An fsync that fails is the save's error; users.json stays as it was.
func TestSlowSaveFails(t *testing.T) {
	dir := t.TempDir()
	s, _ := Open(dir, Options{})
	if err := s.Setup("admin", "secret123"); err != nil {
		t.Fatal(err)
	}
	old := syncFile
	syncFile = func(f *os.File) error { return os.ErrDeadlineExceeded }
	defer func() { syncFile = old }()
	if _, err := s.CreateToken("first", asRole(RoleUser)); err == nil {
		t.Fatal("no error")
	}
	syncFile = old
	fresh, _ := Open(dir, Options{})
	if got := tokenNames(fresh); got != "" {
		t.Errorf("tokens on the disk %q", got)
	}
}
