package generation

import (
	"database/sql"
	"encoding/json"
	"slices"
	"testing"

	"github.com/zhazhahehedian/ai-fusion-video-go/internal/sqlcdb"
)

func TestImageResultItemIDs(t *testing.T) {
	for _, tc := range []struct {
		input string
		valid bool
	}{
		{`{"count":2,"_resultItemIds":[7,2]}`, true},
		{`{"count":1,"_resultItemIds":[7]}`, true},
		{`{}`, false}, {`{"count":0,"_resultItemIds":[]}`, false},
		{`{"count":1,"_resultItemIds":[2]}`, false},
		{`{"count":1,"_resultItemIds":[7,2]}`, false},
		{`{"count":2,"_resultItemIds":[7,7]}`, false},
		{`{"count":2,"_resultItemIds":[7,-2]}`, false},
		{`{"count":2,"_resultItemIds":[7,null]}`, false},
		{`{"count":2,"_resultItemIds":[7,2.4]}`, false},
		{`{"count":1,"_resultItemIds":["7"]}`, false},
	} {
		ids, err := resultItemIDs([]byte(tc.input), 7)
		if (err == nil) != tc.valid || (len(ids) == 2 && ids[1] != 2) {
			t.Errorf("%s: ids=%v err=%v", tc.input, ids, err)
		}
	}
	for _, size := range []int{32, 33} {
		ids := make([]int64, size)
		for i := range ids {
			ids[i] = int64(i + 1)
		}
		body, err := json.Marshal(map[string]any{"count": size, "_resultItemIds": ids})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := resultItemIDs(body, 1); (err == nil) != (size == 32) {
			t.Errorf("size=%d: %v", size, err)
		}
	}
}

func TestImageAggregateStates(t *testing.T) {
	for _, tc := range []struct {
		first, second string
		held, cancel  bool
		success       int64
		state         string
		status        int32
	}{
		{StateRunning, StateSucceeded, true, false, 1, StateRunning, 1},
		{StateNeedsReview, StateFailed, false, false, 0, StateNeedsReview, 1},
		{StateUnknownSubmission, StateNeedsReview, false, false, 0, StateUnknownSubmission, 1},
		{StateUnknownSubmission, StateSucceeded, true, false, 1, StateUnknownSubmission, 1},
		{StateUnknownSubmission, StateSucceeded, false, false, 1, StatePartialFailed, 6},
		{StateUnknownSubmission, StateFailed, false, false, 0, StateFailed, 3},
		{StateUnknownSubmission, StateNeedsReview, true, true, 0, StateCancelRequested, 1},
		{StateSucceeded, StateSucceeded, false, true, 2, StateSucceeded, 2},
		{StateSucceeded, StateCancelled, false, true, 1, StateCancelled, 4},
		{StateSucceeded, StateFailed, false, false, 1, StatePartialFailed, 6},
		{StateFailed, StateCancelled, false, false, 0, StateFailed, 3},
		{StatePartialFailed, StateFailed, false, false, 1, StatePartialFailed, 6},
	} {
		rows := []sqlcdb.ListImageAggregateJobsRow{
			{ItemID: 1, InputJson: []byte(`{"count":1,"_resultItemIds":[1]}`), State: tc.first, PermitHeld: tc.held},
			{ItemID: 2, InputJson: []byte(`{"count":1,"_resultItemIds":[2]}`), State: tc.second},
		}
		for range 2 {
			got, err := summarizeImageJobs(rows, tc.success, tc.cancel)
			if err != nil || got.state != tc.state || got.status != tc.status {
				t.Errorf("%+v: result=%+v err=%v", tc, got, err)
			}
			slices.Reverse(rows)
		}
	}
	rows := []sqlcdb.ListImageAggregateJobsRow{
		{ItemID: 1, InputJson: []byte(`{"count":1,"_resultItemIds":[1]}`), State: StateFailed, ErrorMessage: sql.NullString{Valid: true}},
		{ItemID: 2, InputJson: []byte(`{"count":1,"_resultItemIds":[2]}`), State: StateFailed, ErrorMessage: sql.NullString{String: "首个错误", Valid: true}},
	}
	got, err := summarizeImageJobs(rows, 0, false)
	if err != nil || got.message != rows[1].ErrorMessage {
		t.Fatalf("稳定错误选择: %+v %v", got, err)
	}
}
