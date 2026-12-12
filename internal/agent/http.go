package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
)

type HTTPControlPlane struct {
	BaseURL string
	Client  *http.Client
}

func (c *HTTPControlPlane) httpClient() *http.Client {
	if c.Client != nil {
		return c.Client
	}
	return http.DefaultClient
}

func (c *HTTPControlPlane) Enroll(ctx context.Context, token string) (Enrollment, error) {
	body, err := json.Marshal(map[string]string{"token": token})
	if err != nil {
		return Enrollment{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		strings.TrimRight(c.BaseURL, "/")+"/api/v1/enroll", bytes.NewReader(body))
	if err != nil {
		return Enrollment{}, err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient().Do(req)
	if err != nil {
		return Enrollment{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		message, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return Enrollment{}, fmt.Errorf("enroll: %s: %s", resp.Status, strings.TrimSpace(string(message)))
	}
	var enrollment Enrollment
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&enrollment); err != nil {
		return Enrollment{}, err
	}
	if enrollment.RunnerID == 0 || enrollment.RegistrationToken == "" || enrollment.AgentToken == "" {
		return Enrollment{}, fmt.Errorf("enroll: incomplete response")
	}
	return enrollment, nil
}

func (c *HTTPControlPlane) MachineHeartbeat(ctx context.Context, machineToken string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		strings.TrimRight(c.BaseURL, "/")+"/api/v1/machines/heartbeat", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+machineToken)
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 512))
	if resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("machine heartbeat: %s", resp.Status)
	}
	return nil
}

func (c *HTTPControlPlane) ClaimJob(ctx context.Context, machineToken string) (Enrollment, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		strings.TrimRight(c.BaseURL, "/")+"/api/v1/machines/jobs", nil)
	if err != nil {
		return Enrollment{}, false, err
	}
	req.Header.Set("Authorization", "Bearer "+machineToken)
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return Enrollment{}, false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNoContent {
		return Enrollment{}, false, nil
	}
	if resp.StatusCode != http.StatusOK {
		message, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return Enrollment{}, false, fmt.Errorf("claim: %s: %s", resp.Status, strings.TrimSpace(string(message)))
	}
	var enrollment Enrollment
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&enrollment); err != nil {
		return Enrollment{}, false, err
	}
	if enrollment.RunnerID == 0 || enrollment.RegistrationToken == "" || enrollment.AgentToken == "" {
		return Enrollment{}, false, fmt.Errorf("claim: incomplete response")
	}
	return enrollment, true, nil
}

func (c *HTTPControlPlane) Heartbeat(ctx context.Context, runnerID int64, agentToken, state string) error {
	body, err := json.Marshal(map[string]string{"state": state})
	if err != nil {
		return err
	}
	endpoint := strings.TrimRight(c.BaseURL, "/") + "/api/v1/runners/" + strconv.FormatInt(runnerID, 10) + "/heartbeat"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+agentToken)

	resp, err := c.httpClient().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 512))
	if resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("heartbeat: %s", resp.Status)
	}
	return nil
}
