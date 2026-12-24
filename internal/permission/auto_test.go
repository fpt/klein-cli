package permission

import "testing"

func TestAutoApprove_AllowsCall(t *testing.T) {
	t.Parallel()
	deny := func(tool, pattern string) *RuleSet {
		return &RuleSet{Rules: []PermissionRule{{Tool: tool, Pattern: pattern, Behavior: RuleDeny}}}
	}
	bash := func(c string) map[string]any { return map[string]any{"command": c} }
	file := func(p string) map[string]any { return map[string]any{"file_path": p} }
	edits := func(paths ...string) map[string]any {
		var list []any
		for _, p := range paths {
			list = append(list, file(p))
		}
		return map[string]any{"edits": list}
	}
	const pr = "gh pr create --title x --body y"
	for name, tc := range map[string]struct {
		rules *RuleSet
		args  map[string]any
		tool  string
		want  bool
	}{
		"command":                      {tool: "Bash", args: bash(pr), want: true},
		"chain without deny rules":     {tool: "Bash", args: bash("git add . && " + pr), want: true},
		"unrelated deny rule":          {deny("Bash", "rm *"), bash(pr), "Bash", true},
		"denied command":               {deny("Bash", "rm *"), bash("rm x"), "Bash", false},
		"denied after a space":         {deny("Bash", "rm *"), bash("  rm x"), "Bash", false},
		"denied in a chain":            {deny("Bash", "rm *"), bash("ls; rm x"), "Bash", false},
		"denied in a subshell":         {deny("Bash", "rm *"), bash("(rm x)"), "Bash", false},
		"everything denied, chain":     {deny("*", "rm *"), bash("ls && rm x"), "Bash", false},
		"no command":                   {tool: "Bash", args: map[string]any{}},
		"file":                         {tool: "Write", args: file("a.go"), want: true},
		"denied file":                  {deny("Write", "secret/**"), file("secret/a"), "Write", false},
		"denied file, absolute":        {deny("Write", "secret/**"), file("/work/secret/a"), "Write", false},
		"denied file, roundabout":      {deny("Write", "secret/**"), file("src/../secret/a"), "Write", false},
		"rule absolute, path relative": {deny("Edit", "/work/secret/**"), file("secret/a"), "Edit", false},
		"batch":                        {deny("MultiEdit", "secret/**"), edits("a", "b"), "MultiEdit", true},
		"denied second in a batch":     {deny("MultiEdit", "secret/**"), edits("a", "secret/b"), "MultiEdit", false},
		"batch without paths":          {tool: "MultiEdit", args: map[string]any{"edits": "?"}},
		"unknown tool":                 {tool: "Deploy", args: map[string]any{}},
	} {
		mode := NewAutoApprove(true)
		if got := mode.AllowsCall("/work", tc.tool, tc.args, nil, tc.rules); got != tc.want {
			t.Errorf("%s: allowed = %v, want %v", name, got, tc.want)
		}
		mode.Set(false)
		if mode.AllowsCall("/work", tc.tool, tc.args, tc.rules) {
			t.Errorf("%s: allowed with the mode off", name)
		}
	}
	if (*AutoApprove)(nil).AllowsCall("/work", "Write", file("a")) {
		t.Error("allowed without a switch")
	}
}

func TestAutoApprove_AllowsMCP(t *testing.T) {
	t.Parallel()
	on := NewAutoApprove(true)
	deny := func(tool string) *RuleSet {
		return &RuleSet{Rules: []PermissionRule{{Tool: tool, Behavior: RuleDeny}}}
	}
	for _, tc := range []struct {
		tool, denied string
		want         bool
	}{
		{"create_pr", "delete_repo", true},
		{"create_pr", "create_pr", false},
		{"create_pr", "*", false},
		{"", "delete_repo", false}, // could be the one asked about
		{"", "Bash", true},
	} {
		if got := on.AllowsMCP(tc.tool, deny(tc.denied)); got != tc.want {
			t.Errorf("tool %q with %q denied: allowed = %v, want %v", tc.tool, tc.denied, got, tc.want)
		}
	}
	if NewAutoApprove(false).AllowsMCP("create_pr") {
		t.Error("allowed with the mode off")
	}
}
