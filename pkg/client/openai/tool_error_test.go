package openai

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/fpt/klein-cli/pkg/message"
)

// TestToolErrorReachesModel: a failed tool's error text must be the function
// call output. Sending only Result (empty on failure) let the model carry on
// as if the call had succeeded.
func TestToolErrorReachesModel(t *testing.T) {
	t.Parallel()
	c := &OpenAIClient{OpenAICore: &OpenAICore{model: ModelLuna}}
	call := message.NewToolCallMessage("delete_object", message.ToolArgumentValues{"object": "scratch_cube"})
	failed := message.NewToolResultMessage(call.ID(), "", `there is no object "scratch_cube"`)
	ok := message.NewToolResultMessage(call.ID(), "deleted", "")

	for _, tc := range []struct {
		msg  *message.ToolResultMessage
		want string
	}{
		{failed, `Error: there is no object \"scratch_cube\"`},
		{ok, `"output":"deleted"`},
	} {
		items := c.convertMessagesToResponsesInputItems([]message.Message{call, tc.msg})
		data, err := json.Marshal(items)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), tc.want) {
			t.Errorf("request lacks %s:\n%s", tc.want, data)
		}
	}
}
