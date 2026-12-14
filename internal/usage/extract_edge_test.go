package usage

import (
	"reflect"
	"testing"
)

// Lines that carry no usage row, each for its own reason.
func TestExtractIgnores(t *testing.T) {
	for name, line := range map[string]string{
		"not JSON":              `"usage" is only a word here`,
		"message is a string":   `{"type":"assistant","uuid":"a","message":"usage"}`,
		"no message":            `{"type":"assistant","uuid":"a","note":"usage"}`,
		"usage is not a object": `{"type":"assistant","uuid":"a","message":{"id":"m","model":"claude-opus-5-5","usage":7}}`,
		"no model":              `{"type":"assistant","uuid":"a","message":{"id":"m","usage":{"input_tokens":1}}}`,
		"no id of any kind":     `{"type":"assistant","message":{"model":"claude-opus-5-5","usage":{"input_tokens":1}}}`,
	} {
		if rows := Extract([]byte(line)); rows != nil {
			t.Errorf("%s: %+v", name, rows)
		}
	}
}

// Several advisor calls in one response make one advisor row: the tokens
// add up and the model with the most output gives the row its name. An
// advisor call that names no model counts under the message's model.
func TestExtractMergesAdvisorCalls(t *testing.T) {
	line := `{"type":"assistant","uuid":"a9","effort":"medium","forkedFrom":null,"attributionAgent":7,"message":{"id":"msg_9","model":"claude-sonnet-5","usage":{"input_tokens":1,"output_tokens":2,"iterations":[
{"type":"advisor_message","model":"claude-opus-5-5","input_tokens":10,"output_tokens":5,"cache_read_input_tokens":1,"cache_creation_input_tokens":4,"cache_creation":{"ephemeral_1h_input_tokens":9,"ephemeral_5m_input_tokens":0}},
{"type":"advisor_message","model":"claude-fable-5-2","input_tokens":20,"output_tokens":50,"cache_read_input_tokens":2,"cache_creation_input_tokens":6},
{"type":"advisor_message","model":"claude-opus-5-5","input_tokens":30,"output_tokens":6,"cache_read_input_tokens":3},
{"type":"advisor_message","input_tokens":100,"output_tokens":1}]}}}`
	rows := Extract([]byte(line))
	want := []Row{
		// No iteration of the message itself: the top-level counts are the main row.
		{MessageID: "msg_9", Part: PartMain, Model: "claude-sonnet-5", Effort: "medium", Input: 1, Output: 2},
		// A write split larger than the stated total wins (9 one-hour tokens);
		// a write without a split is a five-minute write.
		{MessageID: "msg_9", Part: PartAdvisor, Model: "claude-fable-5-2", Effort: "medium", Input: 160, Output: 62, CacheRead: 6, CacheWrite1h: 9, CacheWrite5m: 6},
	}
	if !reflect.DeepEqual(rows, want) {
		t.Errorf("rows\n got %+v\nwant %+v", rows, want)
	}
}
