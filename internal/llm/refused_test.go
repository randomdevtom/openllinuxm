package llm

import "testing"

func TestToolsRefused(t *testing.T) {
	for msg, want := range map[string]bool{
		`{"error":"tools not supported by this model"}`:                         true,
		`model does not support tools`:                                          true,
		`invalid tool_call_id: call_3 has no matching assistant tool call`:      false,
		`messages[4]: tool message content must be a string`:                    false,
		`{"error":{"message":"Unrecognized request argument supplied: tools"}}`: true,
	} {
		if got := toolsRefused(msg); got != want {
			t.Errorf("toolsRefused(%q) = %v, want %v", msg, got, want)
		}
	}
}
