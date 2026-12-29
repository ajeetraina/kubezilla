package mcpserver

// Guard decides whether a tool call may proceed. It runs before every tool
// handler; a non-nil error refuses the call and is returned to the agent and
// written to the audit log.
//
// The default is permissive (AllowAll): the tools themselves are read-only or
// propose-only. A governance policy (namespace allow-lists, tool deny-lists,
// change windows) plugs in here.
type Guard interface {
	Allow(tool string, args map[string]any) error
}

// GuardFunc adapts a function to Guard.
type GuardFunc func(tool string, args map[string]any) error

// Allow implements Guard.
func (f GuardFunc) Allow(tool string, args map[string]any) error { return f(tool, args) }

// AllowAll is the permissive default Guard.
var AllowAll Guard = GuardFunc(func(string, map[string]any) error { return nil })
