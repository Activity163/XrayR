package snapshot

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/XrayR-project/XrayR/api"
)

const Version = 1

type Rule struct {
	ID      int    `json:"id"`
	Pattern string `json:"pattern"`
}

type Payload struct {
	Version  int            `json:"version"`
	Identity string         `json:"identity"`
	SavedAt  time.Time      `json:"saved_at"`
	Node     api.NodeInfo   `json:"node"`
	Users    []api.UserInfo `json:"users"`
	Rules    []Rule         `json:"rules,omitempty"`
	Checksum string         `json:"checksum"`
}

type Store struct {
	directory string
	identity  string
	maxAge    time.Duration
	info      api.ClientInfo
	// pruneOnce keeps the directory scan for leftover snapshots to the first save
	// of the process. Nothing new is orphaned once the identity below stopped
	// carrying the node type, so a scan on every save would only cost I/O.
	pruneOnce sync.Once
}

// Identity derives the snapshot file name from the panel host and the node ID.
//
// The node type is deliberately not part of it. It used to be, which meant that
// switching a node between Shadowsocks and VLESS produced a new file and left the
// previous one behind forever: the HKLite node had three such orphans, one per
// type change, each still holding the user list of its time. Without the type in
// the identity a type change overwrites the same file.
func Identity(info api.ClientInfo) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s|%d", normalisedHost(info.APIHost), info.NodeID)))
	return hex.EncodeToString(sum[:])
}

// legacyIdentity is how Identity was computed while the node type was still part
// of it. It is only used to recognise — and then adopt — snapshots written by an
// older build, so an upgrade does not lose the only configuration a node has
// while its panel is unreachable.
func legacyIdentity(host string, nodeID int, nodeType string) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s|%d|%s", normalisedHost(host), nodeID, strings.ToLower(nodeType))))
	return hex.EncodeToString(sum[:])
}

// normalisedHost reduces a panel URL to scheme://host so that a path, a trailing
// slash or a differently cased hostname does not change the identity.
func normalisedHost(raw string) string {
	if parsed, err := url.Parse(raw); err == nil && parsed.Host != "" {
		return strings.ToLower(parsed.Scheme + "://" + parsed.Host)
	}
	return raw
}

func New(directory string, info api.ClientInfo, maxAge time.Duration) *Store {
	return &Store{directory: directory, identity: Identity(info), maxAge: maxAge, info: info}
}

func (s *Store) Save(node *api.NodeInfo, users *[]api.UserInfo, rules *[]api.DetectRule) error {
	if node == nil || users == nil {
		return errors.New("node and users are required")
	}
	copyNode := *node
	if copyNode.REALITYConfig != nil {
		reality := *copyNode.REALITYConfig
		// Private keys are deliberately never persisted. Such a snapshot cannot
		// bootstrap local REALITY but still remains useful for diagnostics.
		reality.PrivateKey = ""
		copyNode.REALITYConfig = &reality
	}
	// Always a non-nil slice: an empty user list is persisted as "users": [],
	// which Load accepts, while a missing or null list stays an incomplete snapshot.
	savedUsers := append(make([]api.UserInfo, 0, len(*users)), (*users)...)
	// The per-user password is not persisted: every adapter this build ships
	// derives it from the UUID (Xboard sets Passwd = UUID for Shadowsocks), so it
	// adds nothing a reader could not compute, while a stale copy on disk outlives
	// the user it belonged to. The UUID stays — it is what keeps the node serving
	// while the panel is unreachable. Load restores the derivation.
	for i := range savedUsers {
		savedUsers[i].Passwd = ""
	}
	payload := Payload{Version: Version, Identity: s.identity, SavedAt: time.Now().UTC(), Node: copyNode, Users: savedUsers}
	if rules != nil {
		for _, rule := range *rules {
			pattern := ""
			if rule.Pattern != nil {
				pattern = rule.Pattern.String()
			}
			payload.Rules = append(payload.Rules, Rule{ID: rule.ID, Pattern: pattern})
		}
	}
	checksum, err := payloadChecksum(payload)
	if err != nil {
		return err
	}
	payload.Checksum = checksum
	data, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.directory, 0o700); err != nil {
		return err
	}
	file, err := os.CreateTemp(s.directory, ".snapshot-*")
	if err != nil {
		return err
	}
	temp := file.Name()
	// The temp file is discarded on every path, including success, where it has
	// already been renamed into place.
	defer func() { _ = os.Remove(temp) }()
	// Every early return below abandons the temp file, so a close failure adds
	// nothing to the error that is already being reported.
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		return err
	}
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := os.Rename(temp, s.path()); err != nil {
		return err
	}
	// Leftovers are removed once per process; a failure only means the next start
	// tries again, which is not a reason to fail writing the current snapshot.
	s.pruneOnce.Do(func() { s.prune(s.path()) })
	return nil
}

func (s *Store) Load() (*api.NodeInfo, *[]api.UserInfo, *[]api.DetectRule, time.Time, error) {
	payload, path, err := s.read()
	if err != nil {
		return nil, nil, nil, time.Time{}, err
	}
	if s.maxAge > 0 && time.Since(payload.SavedAt) > s.maxAge {
		return nil, nil, nil, time.Time{}, errors.New("snapshot is expired")
	}
	// An empty user list is a valid state (the panel removed every user from the
	// node). Only a missing or null list marks the snapshot as incomplete.
	if payload.Node.Port == 0 || payload.Users == nil {
		return nil, nil, nil, time.Time{}, errors.New("snapshot is incomplete")
	}
	rules := make([]api.DetectRule, 0, len(payload.Rules))
	for _, rule := range payload.Rules {
		if rule.Pattern == "" {
			continue
		}
		compiled, err := regexp.Compile(rule.Pattern)
		if err != nil {
			return nil, nil, nil, time.Time{}, fmt.Errorf("invalid cached rule: %w", err)
		}
		rules = append(rules, api.DetectRule{ID: rule.ID, Pattern: compiled})
	}
	users := payload.Users
	for i := range users {
		if users[i].Passwd == "" {
			users[i].Passwd = users[i].UUID
		}
	}
	if payload.Identity != s.identity {
		// A snapshot written by an older build (its identity still contained the
		// node type). Rename rather than rewrite: the timestamp records the last
		// successful panel pull, and rewriting it would silently extend the life of
		// a week-old copy. The next Save replaces the content in the new format.
		if err := os.Rename(path, s.path()); err == nil {
			path = s.path()
		}
	}
	node := payload.Node
	return &node, &users, &rules, payload.SavedAt, nil
}

// read returns the snapshot belonging to this node, adopting one written under a
// legacy identity when needed.
func (s *Store) read() (*Payload, string, error) {
	path := s.path()
	payload, err := s.readFile(path)
	if err == nil {
		if payload.Identity == s.identity || s.isLegacy(payload) {
			return payload, path, nil
		}
		// The file exists but belongs to another node that happens to use the same
		// directory. Treat it as absent instead of serving someone else's users.
		return nil, "", &os.PathError{Op: "open", Path: path, Err: os.ErrNotExist}
	}
	if !os.IsNotExist(err) {
		return nil, "", err
	}
	return s.findLegacy()
}

// findLegacy scans the shared cache directory for a snapshot this node wrote
// before the identity changed, and returns the best usable candidate.
//
// Candidates are discovered without the checksum check: snapshots written by
// older builds cannot be re-checksummed with today's payload struct, so requiring
// it here would hide exactly the files this function exists to find. Every
// candidate is still verified before it is handed to the caller — a snapshot that
// cannot be verified is never used to serve traffic, it is only cleaned up.
func (s *Store) findLegacy() (*Payload, string, error) {
	entries, err := os.ReadDir(s.directory)
	if err != nil {
		return nil, "", &os.PathError{Op: "open", Path: s.path(), Err: os.ErrNotExist}
	}
	type candidate struct {
		payload *Payload
		path    string
		exact   bool
	}
	var candidates []candidate
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		path := filepath.Join(s.directory, entry.Name())
		payload, err := s.decodeFile(path)
		if err != nil || !s.isLegacy(payload) {
			continue
		}
		candidates = append(candidates, candidate{payload: payload, path: path, exact: s.matchesLegacyHost(payload)})
	}
	// An exact host match first: it is the snapshot written by this node against
	// the panel URL it still uses. Then the most recently saved.
	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].exact != candidates[j].exact {
			return candidates[i].exact
		}
		return candidates[i].payload.SavedAt.After(candidates[j].payload.SavedAt)
	})
	for _, candidate := range candidates {
		if err := verifyChecksum(candidate.payload); err != nil {
			continue
		}
		return candidate.payload, candidate.path, nil
	}
	return nil, "", &os.PathError{Op: "open", Path: s.path(), Err: os.ErrNotExist}
}

// isLegacy reports whether payload is a snapshot this node wrote under the old
// identity format.
//
// The node ID is the test rather than the legacy hash: the hash covers the panel
// URL, and a snapshot written before the panel moved (another scheme, port or
// hostname) would never match it. On the HKLite node that left two of three
// orphans in place. Node IDs are unique within a panel, and one cache directory
// belongs to one panel, so the ID is the reliable part.
func (s *Store) isLegacy(payload *Payload) bool {
	return payload.Node.NodeID == s.info.NodeID && payload.Identity != s.identity
}

// matchesLegacyHost reports whether payload's stored identity was produced from
// the panel URL this node uses now, which makes it the best migration candidate
// when several legacy snapshots for the same node exist.
func (s *Store) matchesLegacyHost(payload *Payload) bool {
	return payload.Identity == legacyIdentity(s.info.APIHost, s.info.NodeID, payload.Node.NodeType)
}

// prune removes snapshots this node wrote under the legacy identity. Files that
// belong to another node in the same directory are left alone.
//
// Deletion only needs the node ID and the stored identity, not the checksum: an
// old snapshot that no longer re-checksums is precisely the kind of leftover this
// is meant to remove. Nothing is served from a file deleted here — Load would have
// refused it.
func (s *Store) prune(keep string) {
	entries, err := os.ReadDir(s.directory)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		path := filepath.Join(s.directory, entry.Name())
		if path == keep {
			continue
		}
		payload, err := s.decodeFile(path)
		if err != nil || !s.isLegacy(payload) {
			continue
		}
		_ = os.Remove(path)
	}
}

// decodeFile reads a snapshot without checking its checksum. It is used to decide
// ownership of a file that may predate the current payload struct; every value
// that reaches the node goes through readFile, which verifies it.
func (s *Store) decodeFile(path string) (*Payload, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var payload Payload
	if err := json.Unmarshal(data, &payload); err != nil {
		return nil, err
	}
	if payload.Version != Version {
		return nil, errors.New("snapshot version mismatch")
	}
	return &payload, nil
}

func (s *Store) readFile(path string) (*Payload, error) {
	payload, err := s.decodeFile(path)
	if err != nil {
		return nil, err
	}
	if err := verifyChecksum(payload); err != nil {
		return nil, err
	}
	return payload, nil
}

// verifyChecksum recomputes the checksum of a decoded payload.
func verifyChecksum(payload *Payload) error {
	checksum := payload.Checksum
	payload.Checksum = ""
	expected, err := payloadChecksum(*payload)
	payload.Checksum = checksum
	if err != nil {
		return err
	}
	if checksum != expected {
		return errors.New("snapshot checksum mismatch")
	}
	return nil
}

// Remove deletes the node's snapshot. It is used when the panel disables the
// node, so a later restart during a panel outage cannot resurrect a node the
// operator switched off. Removing a snapshot that does not exist is not an error.
func (s *Store) Remove() error {
	err := os.Remove(s.path())
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func payloadChecksum(payload Payload) (string, error) {
	payload.Checksum = ""
	data, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}
func (s *Store) path() string { return filepath.Join(s.directory, s.identity+".json") }
