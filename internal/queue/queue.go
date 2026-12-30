// Package queue asks Prusa's Print queue extension who put a file on the
// queue.
//
// When the queue starts the next file by itself, the server's audit trail
// names the queue and nobody else: the person who wanted the print is only
// in the queue's own record of the entry. This module reads that record for
// a print no person is named for. Where the queue is not installed, every
// question answers "not there" and the print is attributed as it always was.
package queue

import (
	"context"
	"net/url"

	"github.com/hanzov69/pcl-usage-accounting/internal/charge"
	"github.com/hanzov69/pcl-usage-accounting/internal/partner"
)

// Module is the namespace of the extension asked.
const Module = "com.github.aux.prusa3d.simple-queue"

// Source is how a print names the queue as the one that said whose it is.
const Source = "print-queue"

// Principal is who the server's audit trail names for a print the queue
// started by itself.
const Principal = "sink:simple-queue"

// MayName says the queue's word is taken for a print the audit trail names
// starter for: one the queue started, or one the trail names nobody for,
// which is what this module sees without the role that reads the trail. A
// print another program started is not the queue's to name a person for.
func MayName(starter string) bool { return starter == "" || starter == Principal }

// maxEntries is the most entries of one listing that are looked through.
// The queue holds a few dozen waiting files and at most thirty ended ones.
const maxEntries = 500

// entry is the part of a queue entry that says whose print it is.
type entry struct {
	AddedBy   string `json:"added_by"`
	StartedBy string `json:"started_by"`
	CommandID string `json:"command_id"`
	JobID     string `json:"job_id"`
}

// Client asks the queue through the host, as this module itself.
type Client struct {
	asks *partner.Client
}

// New returns a client. warn is told of a question that went unanswered,
// which includes the queue simply not being installed, and may be nil.
func New(caller partner.Caller, warn func(ctx context.Context, route, why string)) *Client {
	return &Client{asks: partner.New(caller, Module, "the queue extension", warn)}
}

// QueuedBy answers the person a print on a printer was queued by: whoever
// pressed start on the entry, else whoever put the file on the queue. The
// print is known by the server's id of it or by the command that started
// it, since the queue learns the first a moment after the second.
//
// found is false for a print the queue holds no entry for, which is every
// print it did not start, and asked false when it could not be asked.
func (c *Client) QueuedBy(ctx context.Context, deviceID, jobID, commandID string) (subject string, found, asked bool) {
	if deviceID == "" || (jobID == "" && commandID == "") {
		return "", false, false
	}

	printer := "/printers/" + url.PathEscape(deviceID)

	// The entries on the queue first and the ended ones second: an entry
	// moves from the first to the second when its print ends, so read in
	// this order it is in one of them.
	var waiting struct {
		Entries []entry `json:"entries"`
	}

	if !c.asks.Get(ctx, printer, "", &waiting) {
		return "", false, false
	}

	if who, ok := owner(waiting.Entries, jobID, commandID); ok {
		return who, who != "", true
	}

	var ended struct {
		History []entry `json:"history"`
	}

	// Half an answer is none: the entry of a print that just ended is in
	// the history, so the queue has not said the print is not its own.
	if !c.asks.Get(ctx, printer+"/history", "", &ended) {
		return "", false, false
	}

	who, _ := owner(ended.History, jobID, commandID)

	return who, who != "", true
}

// owner answers whose the entry of a print is, and whether the entries hold
// one for it. An entry naming nobody the server could name answers nobody.
func owner(entries []entry, jobID, commandID string) (string, bool) {
	for i, e := range entries {
		if i == maxEntries {
			break
		}

		if (jobID == "" || e.JobID != jobID) && (commandID == "" || e.CommandID != commandID) {
			continue
		}

		for _, who := range []string{e.StartedBy, e.AddedBy} {
			if charge.IsNamedPerson(who) {
				return who, true
			}
		}

		return "", true
	}

	return "", false
}
