package mcp

import (
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
)

// featureCheckLimit bounds the open features of one project that the check
// after a task's DONE reads: one record each. A project with more is not
// read whole; the answer says the check was not made.
const featureCheckLimit = 30

// featureCheckScope and featureCheckJudgment are the notice's fixed
// sentences.
const (
	featureCheckScope = "This check covers the features of the task's own project; a feature of another project that confirms the task " +
		"shows as ready to close in its goal's process numbers."
	featureCheckJudgment = "The hub sets no feature DONE by itself: closing one is a judgment of its check, which may ask for more than its " +
		"confirmed tasks. Read the check, and when you move the feature to DONE, put the evidence in the feature's own evidence_refs."
	featureCheckGoal = "Once this feature is DONE, no mandatory feature of its goal is unfinished: the goal may be ready for the owner to mark REACHED."
)

// readyFeature is one feature the notice names.
type readyFeature struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Mark  string `json:"mark"`
	// Check is the feature's check as its record states it: its
	// acceptance_criteria.
	Check string `json:"check"`
	Goal  string `json:"goal"`
	// GoalNotice and UnfinishedOptional are set for the last unfinished
	// mandatory feature of its goal: the optional features named must be
	// moved, finished or cancelled before the goal is REACHED.
	GoalNotice         string   `json:"goal_notice,omitempty"`
	UnfinishedOptional []string `json:"unfinished_optional,omitempty"`
}

type featureCheckNotice struct {
	ReadyToClose []readyFeature `json:"ready_to_close"`
	Note         string         `json:"note"`
	Scope        string         `json:"scope"`
}

// withFeatureCheck adds to the answer of a write that moved a task to DONE
// the features of the task's project that confirm it and are now ready to
// close. It reads after the write has succeeded and never fails it: a read
// that fails, or a project over the bound, adds one line instead.
func withFeatureCheck(call func(method, path string, body any, key string) (string, error), answer string) string {
	var task struct {
		ID      string `json:"id"`
		Project string `json:"project"`
		State   string `json:"state"`
		Kind    string `json:"kind"`
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(answer), &task) != nil || json.Unmarshal([]byte(answer), &fields) != nil ||
		task.State != "DONE" || task.Kind == "feature" || task.ID == "" || task.Project == "" {
		return answer
	}
	ready, line := featureCheck(call, task.Project, task.ID)
	switch {
	case line != "":
		fields["feature_check_note"], _ = json.Marshal(line)
	case len(ready) > 0:
		fields["feature_check"], _ = json.Marshal(featureCheckNotice{ReadyToClose: ready, Note: featureCheckJudgment, Scope: featureCheckScope})
	default:
		return answer
	}
	out, err := json.MarshalIndent(fields, "", "  ")
	if err != nil {
		return answer
	}
	return string(out)
}

// featureCheck finds the open features of project that confirm task and
// the hub marks ready to close. line is set, and ready nil, when the check
// could not be made.
func featureCheck(call func(method, path string, body any, key string) (string, error), project, task string) (ready []readyFeature, line string) {
	failed := func(err error) ([]readyFeature, string) {
		return nil, "The feature check could not be made (" + err.Error() + "); the task's write stands. Read its features with list_features."
	}
	base := "/v1/projects/" + url.PathEscape(project)
	var open []string
	for after := ""; ; {
		q := url.Values{"kind": {"feature"}, "limit": {"100"}}
		if after != "" {
			q.Set("after", after)
		}
		text, err := call("GET", base+"/tasks?"+q.Encode(), nil, "")
		if err != nil {
			return failed(err)
		}
		var page struct {
			Tasks []struct {
				ID    string `json:"id"`
				State string `json:"state"`
			} `json:"tasks"`
			Next string `json:"next_cursor"`
		}
		if err := json.Unmarshal([]byte(text), &page); err != nil {
			return failed(fmt.Errorf("the features list: %w", err))
		}
		for _, f := range page.Tasks {
			if f.State != "DONE" && f.State != "CANCELLED" {
				open = append(open, f.ID)
			}
		}
		if len(open) > featureCheckLimit {
			return nil, fmt.Sprintf("The feature check was not made: the project has more than %d open features, more than one write reads. "+
				"Read the task's goal with list_features or process_numbers.", featureCheckLimit)
		}
		if page.Next == "" {
			break
		}
		after = page.Next
	}
	type record struct {
		ID           string   `json:"id"`
		Title        string   `json:"title"`
		Dependencies []string `json:"dependencies"`
		Criteria     string   `json:"acceptance_criteria"`
		Feature      *struct {
			Goal string `json:"goal"`
			Mark string `json:"mark"`
		} `json:"feature"`
	}
	var holding []record
	for _, id := range open {
		text, err := call("GET", "/v1/tasks/"+url.PathEscape(id), nil, "")
		if err != nil {
			return failed(err)
		}
		var rec record
		if err := json.Unmarshal([]byte(text), &rec); err != nil {
			return failed(fmt.Errorf("feature %s: %w", id, err))
		}
		if rec.Feature != nil && slices.Contains(rec.Dependencies, task) {
			holding = append(holding, rec)
		}
	}
	type row struct {
		ID    string `json:"id"`
		State string `json:"state"`
		Ready bool   `json:"ready_to_close"`
		Link  struct {
			Mark string `json:"mark"`
		} `json:"feature"`
	}
	goals := map[string][]row{}
	for _, rec := range holding {
		rows, ok := goals[rec.Feature.Goal]
		if !ok {
			text, err := call("GET", base+"/epics/"+url.PathEscape(rec.Feature.Goal)+"/features?include_archived=true", nil, "")
			if err != nil {
				return failed(err)
			}
			var list struct {
				Features  []row `json:"features"`
				Truncated bool  `json:"truncated"`
			}
			if err := json.Unmarshal([]byte(text), &list); err != nil {
				return failed(fmt.Errorf("goal %s's features: %w", rec.Feature.Goal, err))
			}
			if list.Truncated {
				return failed(fmt.Errorf("goal %s has more features than one read returns", rec.Feature.Goal))
			}
			rows = list.Features
			goals[rec.Feature.Goal] = rows
		}
		i := slices.IndexFunc(rows, func(r row) bool { return r.ID == rec.ID })
		if i < 0 || !rows[i].Ready {
			continue
		}
		f := readyFeature{ID: rec.ID, Title: rec.Title, Mark: rec.Feature.Mark, Check: rec.Criteria, Goal: rec.Feature.Goal}
		if f.Mark == "mandatory" {
			last, optional := true, []string{}
			for _, r := range rows {
				unfinished := r.State != "DONE" && r.State != "CANCELLED"
				switch {
				case r.ID == rec.ID || !unfinished:
				case r.Link.Mark == "mandatory":
					last = false
				default:
					optional = append(optional, r.ID)
				}
			}
			if last {
				f.GoalNotice, f.UnfinishedOptional = featureCheckGoal, optional
			}
		}
		ready = append(ready, f)
	}
	return ready, ""
}
