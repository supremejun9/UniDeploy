package jenkins

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strings"
)

// Stage uses Jenkins' native statuses, including UNSTABLE and PAUSED_PENDING_INPUT.
type Stage struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	Status          string `json:"status"`
	StartTimeMillis int64  `json:"startTimeMillis"`
	DurationMillis  int64  `json:"durationMillis"`
}

type StageLog struct {
	Text    string `json:"text"`
	HasMore bool   `json:"hasMore"`
}

var nodeIDPattern = regexp.MustCompile(`^[0-9]+$`)

func (c *Client) GetBuildStages(ctx context.Context, job string, buildID int) ([]Stage, error) {
	var result struct {
		Stages []Stage `json:"stages"`
	}
	_, _, err := c.do(ctx, http.MethodGet, fmt.Sprintf("%s/%d/wfapi/describe", jobPath(job), buildID), &result)
	if result.Stages == nil {
		result.Stages = []Stage{}
	}
	return result.Stages, err
}

// A stage consists of flow nodes. Fetch their logs in Jenkins order rather than
// mistaking the stage start node's (usually empty) log for the entire stage.
func (c *Client) GetStageLog(ctx context.Context, job string, buildID int, stageID string) (*StageLog, error) {
	if !nodeIDPattern.MatchString(stageID) {
		return nil, fmt.Errorf("invalid Jenkins stage ID")
	}
	base := fmt.Sprintf("%s/%d/execution/node/", jobPath(job), buildID)
	var detail struct {
		StageFlowNodes []struct {
			ID    string `json:"id"`
			Name  string `json:"name"`
			Links map[string]struct {
				Href string `json:"href"`
			} `json:"_links"`
		} `json:"stageFlowNodes"`
	}
	if _, _, err := c.do(ctx, http.MethodGet, base+stageID+"/wfapi/describe", &detail); err != nil {
		return nil, err
	}
	result := &StageLog{}
	var text strings.Builder
	for _, node := range detail.StageFlowNodes {
		if !nodeIDPattern.MatchString(node.ID) || node.Links["log"].Href == "" {
			continue
		}
		var log StageLog
		// Never follow upstream hrefs with credentials; construct the known job path.
		if _, _, err := c.do(ctx, http.MethodGet, base+node.ID+"/wfapi/log", &log); err != nil {
			return nil, err
		}
		fmt.Fprintf(&text, "[%s]\n%s\n", node.Name, stageLogText(log.Text))
		result.HasMore = result.HasMore || log.HasMore
		if text.Len() >= 4<<20 {
			result.HasMore = true
			break
		}
	}
	result.Text = text.String()
	return result, nil
}
