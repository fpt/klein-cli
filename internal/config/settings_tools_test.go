package config

import (
	"strings"
	"testing"
)

func TestTaskTrackingSetting(t *testing.T) {
	t.Parallel()
	if got := (ToolsSettings{}).TaskTrackingMode(); got != TaskTrackingDeferred {
		t.Errorf("default mode = %q, want deferred", got)
	}
	for _, mode := range []string{"", TaskTrackingDeferred, TaskTrackingPreload, TaskTrackingOff} {
		s := GetDefaultSettings()
		// appserver needs no API key or model, so this checks only the setting.
		s.LLM.Backend = BackendAppServer
		s.Tools.TaskTracking = mode
		if err := ValidateSettings(s); err != nil {
			t.Errorf("%q rejected: %v", mode, err)
		}
	}
	s := GetDefaultSettings()
	s.Tools.TaskTracking = "sometimes"
	if err := ValidateSettings(s); err == nil || !strings.Contains(err.Error(), "sometimes") {
		t.Errorf("unknown mode should be rejected by name, got %v", err)
	}
}
