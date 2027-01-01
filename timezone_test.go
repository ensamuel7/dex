package main

import (
	"bytes"
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type tzType struct {
	off int32
	dst bool
}

// tzif writes a TZif file. Version 0 is a version 1 file, its data in the
// 32-bit block alone; any later one leaves that block empty, as zic -b slim
// does, and carries the data in the 64-bit block and the footer.
func tzif(version byte, at []int64, idx []byte, types []tzType, footer string) []byte {
	var b bytes.Buffer
	header := func(timecnt, typecnt, charcnt int) {
		b.WriteString("TZif")
		b.WriteByte(version)
		b.Write(make([]byte, 15))
		for _, n := range []int{0, 0, 0, timecnt, typecnt, charcnt} {
			_ = binary.Write(&b, binary.BigEndian, uint32(n))
		}
	}
	data := func(wide bool) {
		for _, t := range at {
			if wide {
				_ = binary.Write(&b, binary.BigEndian, t)
			} else {
				_ = binary.Write(&b, binary.BigEndian, int32(t))
			}
		}
		b.Write(idx)
		for _, t := range types {
			_ = binary.Write(&b, binary.BigEndian, t.off)
			dst := byte(0)
			if t.dst {
				dst = 1
			}
			b.Write([]byte{dst, 0})
		}
		b.WriteString("X\x00")
	}

	if version == 0 {
		header(len(at), len(types), 2)
		data(false)
		return b.Bytes()
	}

	header(0, 0, 0)
	header(len(at), len(types), 2)
	data(true)
	b.WriteString("\n" + footer + "\n")
	return b.Bytes()
}

func buildZoneProgram(t *testing.T, dir, body string) string {
	t.Helper()
	src := filepath.Join(dir, "zones.dx")
	if err := os.WriteFile(src, []byte("import \"time\"\n\nfn main(): void {\n"+body+"}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Chdir(dir)
	bin, err := build(src)
	if err != nil {
		t.Fatal(err)
	}
	return bin
}

func TestZoneFilesUnderTZDIR(t *testing.T) {
	dir := t.TempDir()
	zones := filepath.Join(dir, "zones")
	files := map[string][]byte{
		// Only a footer: everything comes from the rule.
		"Test/Slim": tzif('2', nil, nil, []tzType{{10800, false}}, "<+03>-3<+04>-4,M3.5.0/2,M10.5.0/3"),
		// Version 1: no footer, so the last transition's offset holds forever.
		"Test/Old": tzif(0, []int64{0}, []byte{1}, []tzType{{-3600, false}, {7200, false}}, ""),
		// Jn never counts February 29, so J60 is March 1 every year; a plain n does count it.
		"Test/Julian": tzif('3', nil, nil, []tzType{{-18000, false}}, "<-05>5<-04>,J60/0,J300/0"),
		"Test/Zero":   tzif('3', nil, nil, []tzType{{3600, false}}, "<+01>-1<+02>,59/0,300/0"),
		// A transition naming a type the file does not have.
		"Test/Index": tzif('2', []int64{0}, []byte{3}, []tzType{{0, false}}, "UTC0"),
		"Test/Short": []byte("TZif2\x00\x00\x00"),
		"Test/Text":  []byte("Europe/London is not a TZif file, but it is long enough to have a header's worth of bytes."),
	}
	for name, content := range files {
		path := filepath.Join(zones, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, content, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	bin := buildZoneProgram(t, dir, `    assert(time.isZone("UTC"))
    assert(!time.isZone("Europe/London"))
    assert(!time.isZone("Test"))
    assert(!time.isZone("test/Slim"))
    assert(!time.isZone("Test/Index"))
    assert(!time.isZone("Test/Short"))
    assert(!time.isZone("Test/Text"))
    assert(time.offset("Test/Slim", 1799971200) == 10800)
    assert(time.offset("Test/Slim", 1815609600) == 14400)
    assert(time.offset("Test/Slim", 1806188399) == 10800)
    assert(time.offset("Test/Slim", 1806188400) == 14400)
    assert(time.offset("Test/Old", -1) == -3600)
    assert(time.offset("Test/Old", 0) == 7200)
    assert(time.offset("Test/Old", 7258118400) == 7200)
    assert(time.offset("Test/Julian", 1835499599) == -18000)
    assert(time.offset("Test/Julian", 1835499600) == -14400)
    assert(time.offset("Test/Julian", 1803877199) == -18000)
    assert(time.offset("Test/Julian", 1803877200) == -14400)
    assert(time.offset("Test/Zero", 1835391599) == 3600)
    assert(time.offset("Test/Zero", 1835391600) == 7200)
    assert(time.offset("Test/Zero", 1803855599) == 3600)
    assert(time.offset("Test/Zero", 1803855600) == 7200)
`)
	cmd := exec.Command(bin)
	cmd.Env = append(os.Environ(), "TZDIR="+zones)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}

	// With no zone database at all, as in an image without tzdata, UTC still works.
	bin = buildZoneProgram(t, dir, `    assert(time.isZone("UTC"))
    assert(time.offset("UTC", 1815609600) == 0)
    assert(!time.isZone("Etc/UTC"))
    assert(!time.isZone("Europe/London"))
`)
	cmd = exec.Command(bin)
	cmd.Env = append(os.Environ(), "TZDIR="+filepath.Join(dir, "missing"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestAnUnknownZoneIsARuntimeError(t *testing.T) {
	dir := t.TempDir()
	cases := map[string]string{
		"Nope/Nowhere":  `runtime error: time.offset: unknown time zone "Nope/Nowhere"`,
		"../etc/passwd": "runtime error: time.offset: not a time zone name",
	}
	for zone, want := range cases {
		bin := buildZoneProgram(t, dir, "    let at: long = time.offset(\""+zone+"\", 0)\n    assert(at == 0)\n")
		out, err := exec.Command(bin).CombinedOutput()
		exit, ok := err.(*exec.ExitError)
		if !ok || exit.ExitCode() != 1 || !strings.Contains(string(out), want) {
			t.Errorf("time.offset(%q): got %v\n%s\nwant exit 1 and %q", zone, err, out, want)
		}
	}
}
