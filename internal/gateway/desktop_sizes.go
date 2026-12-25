package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sync"

	"termiplus/internal/naming"
)

// The desktop size a user chose in the console, per user and policy, in
// <BACKUP_DIR>/settings/desktop-sizes.json. The backup store only reads
// <BACKUP_DIR>/snapshots and <BACKUP_DIR>/archived, so this directory is never
// a backup.

const (
	settingsDirName  = "settings"
	desktopSizesName = "desktop-sizes.json"
	// maxDesktopSizeFile and maxDesktopSizeEntries bound the store. The
	// longest entry (user id 128, policy 24 bytes) stays far below
	// maxDesktopSizeFile / maxDesktopSizeEntries.
	maxDesktopSizeFile    = 1 << 20
	maxDesktopSizeEntries = 4096
)

var (
	errSizesBroken = errors.New("the stored desktop sizes are damaged; an administrator must repair or remove settings/" + desktopSizesName)
	errSizesFull   = errors.New("too many stored desktop sizes")
)

type desktopSizeFile struct {
	Version int                          `json:"version"`
	Users   map[string]map[string]string `json:"users"` // user id -> policy -> "WxH"
}

type desktopSizeStore struct {
	path string

	mu    sync.Mutex
	users map[string]map[string]string
	// broken: the file exists but could not be read or is invalid. It is left
	// as it is; no size is used and nothing is written.
	broken bool
}

// openDesktopSizes loads the store below backupDir. It never fails: a problem
// is logged and leaves the store broken, so the gateway starts and every
// workspace has its policy's size.
func openDesktopSizes(backupDir string) *desktopSizeStore {
	s := &desktopSizeStore{
		path:  filepath.Join(backupDir, settingsDirName, desktopSizesName),
		users: map[string]map[string]string{},
	}
	users, err := loadDesktopSizes(s.path)
	if err != nil {
		log.Printf("desktop sizes: %q cannot be used, every workspace has its policy's size: %q", s.path, err)
		s.broken = true
		return s
	}
	s.users = users
	return s
}

func loadDesktopSizes(path string) (map[string]map[string]string, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]map[string]string{}, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxDesktopSizeFile+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxDesktopSizeFile {
		return nil, errors.New("file too large")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var file desktopSizeFile
	if err := dec.Decode(&file); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("unexpected data after the JSON value")
	}
	if file.Version != 1 {
		return nil, fmt.Errorf("unknown version %d", file.Version)
	}
	entries := 0
	for user, policies := range file.Users {
		if !naming.UserID.MatchString(user) || user == specUser {
			return nil, fmt.Errorf("invalid user id %q", user)
		}
		for policy, size := range policies {
			if !naming.PolicyName.MatchString(policy) {
				return nil, fmt.Errorf("invalid policy name %q", policy)
			}
			// parseDesktopSize reads "" as the default: not a stored choice.
			if _, _, err := parseDesktopSize(size); err != nil || size == "" {
				return nil, fmt.Errorf("invalid size %q", size)
			}
			entries++
		}
	}
	if entries > maxDesktopSizeEntries {
		return nil, errSizesFull
	}
	if file.Users == nil {
		file.Users = map[string]map[string]string{}
	}
	return file.Users, nil
}

// get returns the user's choice for a policy, or "".
func (s *desktopSizeStore) get(user, policy string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.users[user][policy]
}

// set stores the user's choice for a policy; "" removes it.
func (s *desktopSizeStore) set(user, policy, size string) error {
	if size != "" {
		if _, _, err := parseDesktopSize(size); err != nil {
			return err
		}
	}
	if !naming.UserID.MatchString(user) || user == specUser || !naming.PolicyName.MatchString(policy) {
		return errors.New("invalid user or workspace")
	}
	return s.update(func(users map[string]map[string]string) bool {
		if users[user][policy] == size {
			return false
		}
		if size == "" {
			delete(users[user], policy)
			if len(users[user]) == 0 {
				delete(users, user)
			}
			return true
		}
		if users[user] == nil {
			users[user] = map[string]string{}
		}
		users[user][policy] = size
		return true
	})
}

// removeUser drops every choice of a user.
func (s *desktopSizeStore) removeUser(user string) error {
	return s.update(func(users map[string]map[string]string) bool {
		_, ok := users[user]
		delete(users, user)
		return ok
	})
}

// update applies change to a copy and keeps it only once it is on disk.
func (s *desktopSizeStore) update(change func(map[string]map[string]string) bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.broken {
		return errSizesBroken
	}
	next := make(map[string]map[string]string, len(s.users))
	for user, policies := range s.users {
		copied := make(map[string]string, len(policies))
		for policy, size := range policies {
			copied[policy] = size
		}
		next[user] = copied
	}
	if !change(next) {
		return nil
	}
	entries := 0
	for _, policies := range next {
		entries += len(policies)
	}
	if entries > maxDesktopSizeEntries {
		return errSizesFull
	}
	data, err := json.Marshal(desktopSizeFile{Version: 1, Users: next})
	if err != nil {
		return err
	}
	if len(data) > maxDesktopSizeFile {
		return errSizesFull
	}
	if err := writePrivateAtomic(s.path, data); err != nil {
		return fmt.Errorf("save desktop sizes: %w", err)
	}
	s.users = next
	return nil
}

// writePrivateAtomic replaces path with data (mode 0600): temp file, fsync,
// rename, fsync of the directory.
func writePrivateAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".new-*") // created with mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // no-op after the rename
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	syncDir(dir)
	return nil
}
