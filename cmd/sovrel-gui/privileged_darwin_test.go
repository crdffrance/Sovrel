package main

import (
	"errors"
	"testing"
)

func TestMacAgentErrorSeparatesCommandFailureFromCancellation(t *testing.T) {
	cause := errors.New("exit status 1")
	for text, want := range map[string]string{
		"0:175: execution error: ERRO[0000] agent failed to start (1)\n": "agent failed to start",
		"0:994: execution error: User canceled. (-128)":                  "Administrator approval was cancelled.",
		"": "exit status 1",
	} {
		if got := macAgentError(text, cause).Error(); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}
