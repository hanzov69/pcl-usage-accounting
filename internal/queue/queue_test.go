package queue_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/prusa3d/prusa-connect/sdk/routesapi"

	"github.com/hanzov69/pcl-usage-accounting/internal/queue"
)

// held is the queue: what it answers for each path, and the paths asked.
type held struct {
	answers map[string]string
	status  map[string]int
	err     error
	asked   []string
}

func (h *held) Call(_ context.Context, params routesapi.CallParams) (routesapi.Response, error) {
	h.asked = append(h.asked, params.Path)

	if h.err != nil {
		return routesapi.Response{}, h.err
	}

	if status, ok := h.status[params.Path]; ok {
		return routesapi.Response{Status: status}, nil
	}

	return routesapi.Response{Status: http.StatusOK, Body: []byte(h.answers[params.Path])}, nil
}

const (
	waiting = `{"device_id":"p1","entries":[
		{"id":"e1","added_by":"user:ana","state":"waiting"},
		{"id":"e2","added_by":"user:bo","state":"sending","command_id":"cmd-2"},
		{"id":"e3","added_by":"user:cy","started_by":"user:dee","state":"printing","command_id":"cmd-3","job_id":"j-3"},
		{"id":"e4","added_by":"sink:robot","state":"printing","command_id":"cmd-4","job_id":"j-4"}
	]}`
	ended = `{"history":[
		{"id":"e0","added_by":"user:eve","state":"ended","command_id":"cmd-0","job_id":"j-0","outcome":"finished"},
		{"id":"e9","added_by":"User:Mallory","state":"ended","job_id":"j-9"}
	]}`
)

func TestWhoQueuedAPrint(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		job, command string
		want         string
		found, asked bool
		history      bool
	}{
		{name: "sent and not opened yet, by its command", job: "j-2", command: "cmd-2", want: "user:bo", found: true, asked: true},
		{name: "started by a person at the queue", job: "j-3", want: "user:dee", found: true, asked: true},
		{name: "ended, from the history", job: "j-0", want: "user:eve", found: true, asked: true, history: true},
		{name: "a print the queue did not start", job: "j-x", command: "cmd-x", asked: true, history: true},
		{name: "queued by a program", job: "j-4", asked: true},
		{name: "a name the server could not have given", job: "j-9", asked: true, history: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			q := &held{answers: map[string]string{"/printers/p1": waiting, "/printers/p1/history": ended}}

			who, found, asked := queue.New(q, nil).QueuedBy(context.Background(), "p1", test.job, test.command)
			if who != test.want || found != test.found || asked != test.asked {
				t.Errorf("QueuedBy = %q, %v, %v, want %q, %v, %v", who, found, asked, test.want, test.found, test.asked)
			}

			// The history is read only for a print the queue does not hold.
			if read := len(q.asked) == 2; read != test.history {
				t.Errorf("the queue was asked %v", q.asked)
			}
		})
	}
}

func TestAQueueThatCannotSay(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	// Not installed, or not approved: not asked, and asked once.
	gone := &held{err: routesapi.ErrCallUnavailable}
	if who, found, asked := queue.New(gone, nil).QueuedBy(ctx, "p1", "j-1", ""); who != "" || found || asked || len(gone.asked) != 1 {
		t.Errorf("an absent queue answered %q, %v, %v over %v", who, found, asked, gone.asked)
	}

	// A printer the queue does not show this module.
	hidden := &held{status: map[string]int{"/printers/p1": http.StatusNotFound}}
	if _, found, asked := queue.New(hidden, nil).QueuedBy(ctx, "p1", "j-1", ""); found || asked {
		t.Errorf("a hidden printer answered found %v, asked %v", found, asked)
	}

	// The history fails after the queue answered: half an answer is none,
	// so what the queue said when the print started stands.
	half := &held{answers: map[string]string{"/printers/p1": `{"entries":[]}`}, status: map[string]int{"/printers/p1/history": http.StatusServiceUnavailable}}
	if who, found, asked := queue.New(half, nil).QueuedBy(ctx, "p1", "j-1", ""); who != "" || found || asked {
		t.Errorf("a failed history answered %q, %v, %v", who, found, asked)
	}

	// Nothing to look a print up by is asked of nobody.
	nobody := &held{}
	if _, _, asked := queue.New(nobody, nil).QueuedBy(ctx, "p1", "", ""); asked || len(nobody.asked) != 0 {
		t.Errorf("a print with no id was asked for: %v", nobody.asked)
	}

	if _, _, asked := queue.New(nobody, nil).QueuedBy(ctx, "", "j-1", ""); asked || len(nobody.asked) != 0 {
		t.Errorf("a print of no printer was asked for: %v", nobody.asked)
	}
}
