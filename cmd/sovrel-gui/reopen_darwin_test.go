package main

import (
	"crypto/rand"
	"slices"
	"strings"
	"testing"
)

func TestMacUpdateReopenUsesProtectedBundle(t *testing.T) {
	request := rand.Text()
	for _, background := range []bool{false, true} {
		args := []string{"--after-update", request}
		if background {
			args = append(args, "--background")
		}
		for _, legacy := range []bool{false, true} {
			launch, err := macReopenArgs(args, legacy)
			if err != nil {
				t.Fatal(err)
			}
			want := []string{"-n"}
			if background {
				want = append(want, "-g")
			}
			mode := "--after-update"
			if legacy {
				mode = "--mac-update-result"
				t.Setenv(macLaunchRequest, "")
			} else {
				want = append(want, "--env", macLaunchRequest+"="+request)
				t.Setenv(macLaunchRequest, request)
			}
			want = append(want, macProtectedBundle, "--args", mode)
			want = append(want, args[1:]...)
			if !slices.Equal(launch, want) {
				t.Fatalf("launch %q, want %q", launch, want)
			}
			// A second pass must enter the GUI without triggering another launch.
			if handled, err := runDesktopUpdateMode(launch[slices.Index(launch, "--args")+1:]); err != nil || handled {
				t.Fatalf("unexpected second handoff: handled=%t err=%v", handled, err)
			}
		}
	}
}

func TestMacReopenRejectsInvalidRequest(t *testing.T) {
	request := rand.Text()
	for _, args := range [][]string{nil, {"--after-update"}, {"--after-update", ""}, {"--after-update", strings.Repeat("X", 65)}, {"--after-update", request + "="}, {"--after-update", request, "--version"}, {"--agent", request}} {
		if _, err := macReopenArgs(args, false); err == nil {
			t.Fatalf("accepted %q", args)
		}
	}
	if err := reopenUnixDesktop(macProtectedGUI+".previous", []string{"--after-update", request}); err == nil {
		t.Fatal("launched rollback helper")
	}
}
