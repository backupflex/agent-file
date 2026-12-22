package source

// Filters are include/exclude glob patterns applied during the walk.
//
// Matching semantics (against the slash-separated path relative to
// Config.Path, e.g. "sub/c.txt"): a pattern matches when it matches
// the full relative path OR the entry base name, using [path.Match]
// syntax ("*" does not cross "/"). Empty includes means include
// everything; excludes always win over includes. Empty patterns are
// rejected at run time.
type Filters struct {
	Includes []string `json:"includes,omitempty"`
	Excludes []string `json:"excludes,omitempty"`
}

// Config selects and parameterizes a Source.
//
// Path is only meaningful for the file source. Other source types
// (waves 2-4) reuse this struct and ignore fields they do not need.
type Config struct {
	Type     string   `json:"type"`
	Path     string   `json:"path,omitempty"`
	Includes []string `json:"includes,omitempty"`
	Excludes []string `json:"excludes,omitempty"`
}

// Filters returns the include/exclude filters of the source config.
func (c Config) Filters() Filters {
	return Filters{Includes: c.Includes, Excludes: c.Excludes}
}

// TaskConfig is the per-task source configuration handed to Source.Run.
//
// Schedule is the optional cron expression. Persistence and firing of
// schedules belong to later tasks; here it is just carried config.
type TaskConfig struct {
	ID       string `json:"id"`
	Source   Config `json:"source"`
	Schedule string `json:"schedule,omitempty"`
}
