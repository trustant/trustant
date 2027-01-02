// Copyright 2025-2026 Nuvolaris Inc
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published
// by the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU Affero General Public License for more details.
//
// You should have received a copy of the GNU Affero General Public License
// along with this program.  If not, see <https://www.gnu.org/licenses/>.

package main

// store.go keeps the accounts and the OAuth tokens in one JSON file on the
// gateway's volume, written atomically. Only hashes of the tokens are stored. One
// replica only.

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Account states.
const (
	stateCreating = "creating" // the OpenServerless user and the pod are being made
	stateActive   = "active"
	stateRemoving = "removing" // nobody gets in; the name is free when all is deleted
)

type Account struct {
	Name     string    `json:"name"`
	Email    string    `json:"email"`
	PodToken string    `json:"pod_token"`
	State    string    `json:"state"`
	Created  time.Time `json:"created"`
	Starter  string    `json:"starter,omitempty"` // what the app was made from; empty in old accounts
	Terms    time.Time `json:"terms,omitzero"`    // when terms and privacy policy were accepted
	Custom   bool      `json:"custom,omitempty"`  // made by a request (custom.go)
}

func (a Account) starter() string {
	if a.Starter == "" {
		return firstStarter
	}
	return a.Starter
}

// Token is an OAuth access or refresh token, stored under its hash.
type Token struct {
	Kind    string    `json:"kind"` // access, refresh, gone
	User    string    `json:"user"`
	Client  string    `json:"client"`
	Family  string    `json:"family"` // all tokens born of one sign-in
	Expires time.Time `json:"expires"`
	Rotated time.Time `json:"rotated,omitzero"`
}

type state struct {
	ClientKey string              `json:"client_key"` // signs the OAuth client ids
	Accounts  map[string]*Account `json:"accounts"`
	Tokens    map[string]*Token   `json:"tokens"`
	Requests  map[string]*Request `json:"requests,omitempty"` // customizations, by the hash of their id
}

type Store struct {
	mu   sync.Mutex
	path string
	s    state
	now  func() time.Time
}

func openStore(path string, now func() time.Time) (*Store, error) {
	st := &Store{path: path, now: now}
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	if err == nil {
		// Never start over an unreadable file: it lists what exists.
		if err := json.Unmarshal(data, &st.s); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
	}
	if st.s.Accounts == nil {
		st.s.Accounts = map[string]*Account{}
	}
	if st.s.Tokens == nil {
		st.s.Tokens = map[string]*Token{}
	}
	if st.s.Requests == nil {
		st.s.Requests = map[string]*Request{}
	}
	if st.s.ClientKey == "" {
		st.s.ClientKey = randomToken()
	}
	for _, a := range st.s.Accounts {
		if a.State == "pending" { // of #311; the email is proven at each sign-in now
			a.State = stateActive
		}
		a.Email = normalEmail(a.Email) // stored as typed before #379
	}
	return st, st.saveLocked()
}

func (st *Store) saveLocked() error {
	data, err := json.MarshalIndent(&st.s, "", " ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(st.path), ".state-*") // mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.Write(data); err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), st.path)
}

// update runs fn on the state and saves it when fn succeeds. fn must check
// before it changes anything.
func (st *Store) update(fn func(s *state) error) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	if err := fn(&st.s); err != nil {
		return err
	}
	return st.saveLocked()
}

// find returns a copy of the first account that matches.
func (st *Store) find(match func(a *Account) bool) (Account, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	for _, a := range st.s.Accounts {
		if match(a) {
			return *a, true
		}
	}
	return Account{}, false
}

func (st *Store) account(name string) (Account, bool) {
	return st.find(func(a *Account) bool { return a.Name == name })
}

// byEmail ignores the accounts being removed: their email is free at once.
func (st *Store) byEmail(email string) (Account, bool) {
	return st.find(func(a *Account) bool { return a.Email == email && a.State != stateRemoving })
}

func (st *Store) accounts() []Account {
	st.mu.Lock()
	defer st.mu.Unlock()
	out := make([]Account, 0, len(st.s.Accounts))
	for _, a := range st.s.Accounts {
		out = append(out, *a)
	}
	return out
}

func (st *Store) setState(name, to string, from ...string) error {
	return st.update(func(s *state) error {
		a := s.Accounts[name]
		if a == nil {
			return errNoAccount
		}
		for _, f := range from {
			if a.State == f {
				a.State = to
				if to == stateRemoving {
					s.disconnect(name)
				}
				return nil
			}
		}
		return fmt.Errorf("account %s is %s", name, a.State)
	})
}

var (
	errNoAccount  = errors.New("no such account")
	errEmailTaken = errors.New("there is already an account with this email")
	errNameTaken  = errors.New("this user name is already taken")
	errFull       = errors.New("the test server is full: try again later")
)

// reserve adds a new account in the creating state. Under the store's lock, so
// two registrations can take neither the same name nor the same email.
func (st *Store) reserve(a *Account, max int) error {
	return st.update(func(s *state) error {
		live := 0
		for _, other := range s.Accounts {
			if other.State == stateRemoving {
				continue
			}
			live++
			if other.Email == a.Email {
				return errEmailTaken
			}
		}
		if live >= max {
			return errFull
		}
		if s.Accounts[a.Name] != nil {
			return errNameTaken
		}
		s.Accounts[a.Name] = a
		return nil
	})
}

// rename gives an account being created another name.
func (st *Store) rename(from, to string) error {
	return st.update(func(s *state) error {
		a := s.Accounts[from]
		if a == nil {
			return errNoAccount
		}
		if s.Accounts[to] != nil {
			return errNameTaken
		}
		delete(s.Accounts, from)
		renamed := *a
		renamed.Name = to
		s.Accounts[to] = &renamed
		return nil
	})
}

func (st *Store) nameFree(name string) bool {
	_, used := st.account(name)
	return !used
}

// disconnect ends the tokens of a removed user. The access tokens stay until
// they expire (an hour at most) as "gone", tied to nobody: with them the agent
// and the open view are told why they are disconnected (gone.go).
func (s *state) disconnect(user string) {
	for k, t := range s.Tokens {
		if t.User != user {
			continue
		}
		if t.Kind == "access" {
			t.Kind, t.User = "gone", ""
		} else {
			delete(s.Tokens, k)
		}
	}
}

// drop forgets an account and its tokens.
func (st *Store) drop(name string) error {
	return st.update(func(s *state) error {
		for k, t := range s.Tokens {
			if t.User == name {
				delete(s.Tokens, k)
			}
		}
		delete(s.Accounts, name)
		return nil
	})
}

// prune drops the expired tokens, and the refresh tokens replaced a day ago: by
// then they are only refused, like any unknown one.
func (st *Store) prune() error {
	return st.update(func(s *state) error {
		now := st.now()
		for k, t := range s.Tokens {
			if now.After(t.Expires) || (!t.Rotated.IsZero() && now.Sub(t.Rotated) > 24*time.Hour) {
				delete(s.Tokens, k)
			}
		}
		for k, r := range s.Requests {
			if r.expired(now) {
				delete(s.Requests, k)
			}
		}
		return nil
	})
}

func hashToken(t string) string {
	sum := sha256.Sum256([]byte(t))
	return hex.EncodeToString(sum[:])
}

func randomToken() string {
	b := make([]byte, 32)
	rand.Read(b) // never fails (crypto/rand)
	return base64.RawURLEncoding.EncodeToString(b)
}
