package cli

// Classes.
const (
	ClassRead       = "read"
	ClassWrite      = "write"
	ClassMoveFolder = "move_folder"
	ClassNone       = "none"
)

// Spec is one command in the catalog `files commands --json` publishes.
type Spec struct {
	Command string `json:"command"`
	Class   string `json:"class"`
	// FlagClass names flags that raise the class.
	FlagClass map[string]string `json:"flag_class,omitempty"`
	Since     string            `json:"since,omitempty"`
	Summary   string            `json:"summary"`
}

var registry = []Spec{
	{Command: "accounts", Class: ClassNone, Summary: "List configured accounts"},
	{Command: "auth login", Class: ClassNone, Summary: "Sign in (people only, local mode)"},
	{Command: "auth logout", Class: ClassNone, Summary: "Revoke where possible and delete the stored credential (local mode)"},
	{Command: "auth status", Class: ClassNone, Summary: "Mode, account, sign-in path and connection state (no network)"},
	{Command: "commands", Class: ClassNone, Summary: "List every command (--json for the catalog)"},
	{Command: "config path", Class: ClassNone, Summary: "Print the config file path"},
	{Command: "config set", Class: ClassNone, Summary: "Set a config value"},
	{Command: "config unset", Class: ClassNone, Summary: "Remove a config value"},
	{Command: "drop", Class: ClassRead, Summary: "Remove unchanged copies; changes nothing in the storage"},
	{Command: "init", Class: ClassNone, Summary: "Set up an account interactively (local mode, needs a terminal)"},
	{Command: "info", Class: ClassRead, Summary: "Size, change, editor, permissions and copy state of one item"},
	{Command: "ls", Class: ClassRead, Summary: "One level of a folder"},
	{Command: "mkdir", Class: ClassWrite, Summary: "Create a folder, never over an existing one"},
	{Command: "mv", Class: ClassWrite, FlagClass: map[string]string{"--force": ClassMoveFolder}, Summary: "Rename or move inside one top-level folder, never onto an existing item"},
	{Command: "pull", Class: ClassRead, Summary: "Fetch files or folders as local copies (--side, --theirs, --dry-run)"},
	{Command: "push", Class: ClassWrite, Summary: "Write modified copies back with a precondition (--new for new files)"},
	{Command: "search", Class: ClassRead, Summary: "Search by name (or content), at most 50 hits"},
	{Command: "status", Class: ClassRead, Summary: "Modified, new, unknown, conflicts and connection, per account"},
	{Command: "version", Class: ClassNone, Summary: "Print the version"},
}
