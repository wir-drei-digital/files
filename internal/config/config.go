// Package config reads the accounts. In local mode the file is
// <UserConfigDir>/files/config.json (0600 in 0700), written through a temp
// file. In proxy mode the file comes from FILES_CONFIG, holds no secret and
// is read-only to files.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Modes.
const (
	ModeLocal = "local"
	ModeProxy = "proxy"
)

// Policy of an account.
type Policy struct {
	ReadOnly       bool  `json:"read_only,omitempty"`
	AllowMove      *bool `json:"allow_move,omitempty"`
	MaxCopiesBytes int64 `json:"max_copies_bytes,omitempty"`
}

// MoveAllowed defaults to true.
func (p Policy) MoveAllowed() bool { return p.AllowMove == nil || *p.AllowMove }

// Account is one named account.
type Account struct {
	Backend string `json:"backend"`
	Server  string `json:"server,omitempty"`
	Login   string `json:"login,omitempty"`
	Copies  string `json:"copies,omitempty"`
	Policy  Policy `json:"policy,omitempty"`
	// Auth is the sign-in path for SharePoint: m365 or own.
	Auth        string   `json:"auth,omitempty"`
	M365Account string   `json:"m365_account,omitempty"`
	M365Bin     string   `json:"m365_bin,omitempty"`
	Libraries   []string `json:"libraries,omitempty"`
	ClientID    string   `json:"client_id,omitempty"`
	Storage     string   `json:"storage,omitempty"`
	// ConnectionID names the platform connection (proxy mode only).
	ConnectionID string `json:"connection_id,omitempty"`
	// Connected is false for a storage the actor has not connected (proxy
	// mode only); absent means connected.
	Connected *bool `json:"connected,omitempty"`
}

// Identity names who is signed in where, <backend>:<host and path>/<login>,
// or "" without a login. Copies belong to it: the name of an account stays
// the same when somebody else signs in under it.
func (a *Account) Identity() string {
	if a.Login == "" {
		return ""
	}
	at := a.Server
	if u, err := url.Parse(a.Server); err == nil && u.Host != "" {
		at = u.Host + strings.TrimSuffix(u.Path, "/")
	}
	return a.Backend + ":" + strings.ToLower(at+"/"+a.Login)
}

// Connected reports whether the account may send requests. Only proxy mode
// knows accounts that are listed but not connected.
func (r *Resolved) Connected(a *Account) bool {
	return r.Mode != ModeProxy || a.Connected == nil || *a.Connected
}

// File is the config file.
type File struct {
	DefaultAccount string              `json:"default_account,omitempty"`
	Lang           string              `json:"lang,omitempty"`
	Accounts       map[string]*Account `json:"accounts"`
}

// Resolved is the config plus the environment.
type Resolved struct {
	File     *File
	Path     string
	Mode     string
	Lang     string
	ReadOnly bool
	// AllowCustomBase lets credentials go to an address other than the
	// account's own (tests).
	AllowCustomBase bool
	Home            string
}

// Err carries a message key for the CLI to translate.
type Err struct {
	Key  string
	Args []any
}

func (e *Err) Error() string { return e.Key }

func errf(key string, args ...any) error { return &Err{Key: key, Args: args} }

// Resolve reads mode, path and file. proxyOnly forces proxy mode.
func Resolve(getenv func(string) string, proxyOnly bool) (*Resolved, error) {
	r := &Resolved{Mode: ModeLocal}
	switch m := strings.TrimSpace(getenv("FILES_MODE")); m {
	case "", ModeLocal:
	case ModeProxy:
		r.Mode = ModeProxy
	default:
		return nil, errf("cli.mode_bad")
	}
	if proxyOnly {
		r.Mode = ModeProxy
	}
	r.ReadOnly = getenv("FILES_READ_ONLY") == "1"
	r.AllowCustomBase = getenv("FILES_ALLOW_CUSTOM_BASE") == "1"
	r.Home = getenv("HOME")
	if r.Home == "" {
		r.Home, _ = os.UserHomeDir()
	}
	r.Path = getenv("FILES_CONFIG")
	if r.Path == "" {
		if r.Mode == ModeProxy {
			return nil, errf("cli.proxy_config")
		}
		dir := getenv("FILES_CONFIG_DIR")
		if dir == "" {
			ucd, err := os.UserConfigDir()
			if err != nil {
				return nil, err
			}
			dir = filepath.Join(ucd, "files")
		}
		r.Path = filepath.Join(dir, "config.json")
	}
	f, err := Load(r.Path)
	if err != nil {
		return nil, err
	}
	r.File = f
	r.Lang = f.Lang
	if r.Lang == "" {
		r.Lang = getenv("FILES_LANG")
	}
	if r.Lang == "" {
		r.Lang = getenv("LANG")
	}
	if err := r.validate(); err != nil {
		return nil, err
	}
	return r, nil
}

// Load reads a config file; a missing file is an empty config.
func Load(path string) (*File, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return &File{Accounts: map[string]*Account{}}, nil
	}
	if err != nil {
		return nil, errf("cli.config_read", err.Error())
	}
	f := &File{}
	if err := json.Unmarshal(b, f); err != nil {
		return nil, errf("cli.config_read", err.Error())
	}
	if f.Accounts == nil {
		f.Accounts = map[string]*Account{}
	}
	return f, nil
}

// Save writes the file 0600 in a 0700 folder, through a temp file.
func Save(path string, f *File) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".config-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// CopiesRoot is the absolute copies folder of an account.
func (r *Resolved) CopiesRoot(name string, a *Account) string {
	c := a.Copies
	if c == "" {
		if r.Mode == ModeProxy {
			c = "/files/" + name
		} else {
			c = filepath.Join("~", "Files", name)
		}
	}
	if c == "~" || strings.HasPrefix(c, "~/") || strings.HasPrefix(c, `~\`) {
		c = filepath.Join(r.Home, c[1:])
	}
	abs, err := filepath.Abs(c)
	if err != nil {
		return c
	}
	return abs
}

// Names lists the accounts, sorted.
func (f *File) Names() []string {
	var out []string
	for n := range f.Accounts {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

func (r *Resolved) validate() error {
	ns := r.File.Names()
	for i, a := range ns {
		for _, b := range ns[i+1:] {
			ra, rb := r.CopiesRoot(a, r.File.Accounts[a]), r.CopiesRoot(b, r.File.Accounts[b])
			if within(ra, rb) || within(rb, ra) {
				return errf("cli.overlap", a, b)
			}
		}
	}
	return nil
}

func within(p, dir string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// Pick chooses the account: the flag, FILES_ACCOUNT, default_account, or
// the only one.
func (r *Resolved) Pick(flag, env string) (string, *Account, error) {
	name := flag
	if name == "" {
		name = env
	}
	if name == "" {
		name = r.File.DefaultAccount
	}
	if name == "" {
		switch len(r.File.Accounts) {
		case 0:
			return "", nil, errf("cli.no_accounts")
		case 1:
			name = r.File.Names()[0]
		default:
			return "", nil, errf("cli.need_account")
		}
	}
	a, ok := r.File.Accounts[name]
	if !ok {
		return "", nil, errf("cli.unknown_account", name)
	}
	return name, a, nil
}

// Set applies `config set <key> <value>`. Keys: default_account, lang,
// account.<name>.<field>, account.<name>.policy.<field>.
func (f *File) Set(key, value string) error {
	switch key {
	case "default_account":
		f.DefaultAccount = value
		return nil
	case "lang":
		f.Lang = value
		return nil
	}
	parts := strings.SplitN(key, ".", 3)
	if len(parts) != 3 || parts[0] != "account" || parts[1] == "" {
		return errf("cli.unknown_key", key)
	}
	a := f.Accounts[parts[1]]
	if a == nil {
		a = &Account{}
	}
	if err := a.set(parts[2], value); err != nil {
		return err
	}
	f.Accounts[parts[1]] = a
	return nil
}

func (a *Account) set(field, v string) error {
	switch field {
	case "backend":
		a.Backend = v
	case "server":
		a.Server = v
	case "login":
		a.Login = v
	case "copies":
		a.Copies = v
	case "auth":
		a.Auth = v
	case "m365_account":
		a.M365Account = v
	case "m365_bin":
		a.M365Bin = v
	case "client_id":
		a.ClientID = v
	case "storage":
		a.Storage = v
	case "libraries":
		a.Libraries = strings.Split(v, ",")
	case "policy.read_only":
		b, err := strconv.ParseBool(v)
		if err != nil {
			return errf("cli.unknown_key", field)
		}
		a.Policy.ReadOnly = b
	case "policy.allow_move":
		b, err := strconv.ParseBool(v)
		if err != nil {
			return errf("cli.unknown_key", field)
		}
		a.Policy.AllowMove = &b
	case "policy.max_copies_bytes":
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return errf("cli.unknown_key", field)
		}
		a.Policy.MaxCopiesBytes = n
	default:
		return errf("cli.unknown_key", "account.<name>."+field)
	}
	return nil
}

// Unset removes a key; account.<name> removes the whole account.
func (f *File) Unset(key string) error {
	switch key {
	case "default_account":
		f.DefaultAccount = ""
		return nil
	case "lang":
		f.Lang = ""
		return nil
	}
	parts := strings.SplitN(key, ".", 3)
	if len(parts) == 2 && parts[0] == "account" {
		delete(f.Accounts, parts[1])
		if f.DefaultAccount == parts[1] {
			f.DefaultAccount = ""
		}
		return nil
	}
	if len(parts) == 3 && parts[0] == "account" && f.Accounts[parts[1]] != nil {
		zero := ""
		if parts[2] == "policy.allow_move" {
			f.Accounts[parts[1]].Policy.AllowMove = nil
			return nil
		}
		if parts[2] == "policy.read_only" {
			f.Accounts[parts[1]].Policy.ReadOnly = false
			return nil
		}
		if parts[2] == "policy.max_copies_bytes" {
			f.Accounts[parts[1]].Policy.MaxCopiesBytes = 0
			return nil
		}
		if parts[2] == "libraries" {
			f.Accounts[parts[1]].Libraries = nil
			return nil
		}
		return f.Accounts[parts[1]].set(parts[2], zero)
	}
	return errf("cli.unknown_key", key)
}

// String for debugging.
func (a *Account) String() string { return fmt.Sprintf("%s %s", a.Backend, a.Server) }
