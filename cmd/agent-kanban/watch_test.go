package main

import "testing"

func TestMentionRe(t *testing.T) {
	re := mentionRe("claude")
	for s, want := range map[string]bool{
		"@claude please check": true, "hey @Claude.": true, "ok @claude": true, "(@claude)": true,
		"@agent look": true, "@Agent.": true, "@agents": false, "@pi no": false,
		"@claude-2 do it": false, "@claudes": false, "me@claude.dev": false, "claude": false, "@@claude": false,
	} {
		if re.MatchString(s) != want {
			t.Errorf("%q: want %v", s, want)
		}
	}
}

func TestTaskNum(t *testing.T) {
	for in, want := range map[string]string{"KB-12": "12", "kb-12": "12", "12": "12", "": ""} {
		if got := taskNum(in); got != want {
			t.Errorf("%q: got %q", in, got)
		}
	}
}
