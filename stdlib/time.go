package stdlib

import (
	_ "embed"

	"github.com/ensamuel7/dex/ast"
)

//go:embed cruntime/time.c
var timeRuntimeBase string

//go:embed cruntime/time_zone.c
var timeZoneRuntime string

var timeRuntime = timeRuntimeBase + timeZoneRuntime

func init() {
	Register(&Module{
		Name: "time",
		Funcs: map[string]FuncDef{
			"now": {
				Params:     []ast.Type{},
				ReturnType: ast.TypeLong,
				CName:      "dex_time_now",
				Doc:        "Milliseconds on a monotonic clock, for measuring intervals: not a date (time.unixNow is).",
			},
			"nowNs": {
				Params:     []ast.Type{},
				ReturnType: ast.TypeLong,
				CName:      "dex_time_now_ns",
				Doc:        "Nanoseconds on a monotonic clock, for measuring intervals: not a date (time.unixNow is).",
			},
			"sleep": {
				Params:     []ast.Type{ast.TypeInt},
				ParamNames: []string{"ms"},
				ReturnType: ast.TypeVoid,
				CName:      "dex_time_sleep",
				Doc:        "Sleep for the specified number of milliseconds.",
			},
			"setTimeout": {
				Params:     nil,
				ParamNames: []string{"fn", "ms"},
				ReturnType: ast.TypeVoid,
				CName:      "",
				Doc:        "Call a function once after the specified number of milliseconds.",
			},
			"setInterval": {
				Params:     nil,
				ParamNames: []string{"fn", "ms"},
				ReturnType: ast.TypeVoid, // actual return type resolved by checker
				CName:      "",
				Doc:        "Call a function repeatedly every specified number of milliseconds. Returns a timer ID.",
			},
			"clearInterval": {
				Params:     []ast.Type{ast.TypeInt},
				ParamNames: []string{"id"},
				ReturnType: ast.TypeVoid,
				CName:      "dex_time_clear_interval",
				Doc:        "Stop a repeating interval by its timer ID.",
			},
			"format": {
				Params:     []ast.Type{ast.TypeLong, ast.TypeString},
				ParamNames: []string{"timestamp", "layout"},
				ReturnType: ast.TypeString,
				CName:      "dex_time_format",
				Doc:        "Format a Unix timestamp (seconds) using a strftime layout or \"iso8601\".",
			},
			"isoNow": {
				Params:     []ast.Type{},
				ReturnType: ast.TypeString,
				CName:      "dex_time_iso_now",
				Doc:        "Return the current time as an ISO 8601 string (UTC).",
			},
			"isZone": {
				Params:     []ast.Type{ast.TypeString},
				ParamNames: []string{"zone"},
				ReturnType: ast.TypeBool,
				CName:      "dex_time_is_zone",
				RawParams:  []int{0},
				Doc:        "Whether zone names a time zone time.offset can use: \"UTC\", or an IANA name such as \"Europe/London\" that the zone database ($TZDIR, else /usr/share/zoneinfo) has a readable file for. False for a name with .., a leading / or anything but letters, digits, _ - + and /.",
			},
			"offset": {
				Params:     []ast.Type{ast.TypeString, ast.TypeLong},
				ParamNames: []string{"zone", "at"},
				ReturnType: ast.TypeLong,
				CName:      "dex_time_offset",
				RawParams:  []int{0},
				Doc:        "Seconds east of UTC that zone keeps at the Unix instant at (seconds), daylight saving included: 3600 for Europe/London in summer, -18000 for America/New_York in winter. Read from the zone's TZif file, cached, and never through the process's TZ. A zone time.isZone rejects stops the program with a runtime error, as an index out of bounds does, so check a zone from outside the program with isZone first.",
			},
			"unixNow": {
				Params:     []ast.Type{},
				ReturnType: ast.TypeLong,
				CName:      "dex_time_unix_now",
				Doc:        "Return the current Unix timestamp in seconds (wall clock).",
			},
		},
		CFlags:   []string{"-pthread"},
		CRuntime: timeRuntime,
	})
}
