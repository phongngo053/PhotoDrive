package main

import (
	"flag"
	"strings"
	"testing"
)

func TestMountMode(t *testing.T) {
	for _, tc := range []struct {
		args                   string
		write, resume, invalid bool
	}{
		{"", true, false, false},
		{"-resume", true, true, false},
		{"-startup", true, true, false},
		{"-resume -writeback", true, true, false},
		{"-writeback=false", false, false, false},
		{"-startup -writeback=false", false, true, false},
		{"-offline", false, false, false},
		{"-offline -writeback=false", false, false, false},
		{"-offline -writeback", false, false, true},
		{"-offline -resume", false, false, true},
	} {
		t.Run(tc.args, func(t *testing.T) {
			var mode mountMode
			flags := flag.NewFlagSet("test", flag.ContinueOnError)
			mode.flags(flags)
			if err := flags.Parse(strings.Fields(tc.args)); err != nil {
				t.Fatal(err)
			}
			explicit := map[string]bool{}
			flags.Visit(func(f *flag.Flag) { explicit[f.Name] = true })
			err := mode.resolve(explicit, "", false)
			if (err != nil) != tc.invalid || err == nil && (mode.write != tc.write || mode.resume != tc.resume) {
				t.Fatalf("got %+v, err=%v", mode, err)
			}
		})
	}
}
