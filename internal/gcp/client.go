// Package gcp provisions Compute Engine instances with a service account.
package gcp

import (
	"context"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/jwtsign"
	"github.com/nsgo-dev/nsgo-labic/internal/pemkey"
)

const cloudPlatformScope = "https://www.googleapis.com/auth/cloud-platform"

type Spec struct {
	Project     string
	Zone        string
	MachineType string
	Image       string
	Name        string
	Metadata    map[string]string
	Labels      map[string]string
	Network     string
	Subnet      string
	// MaxRunSeconds deletes the instance after this time even when nothing
	// else does. Zero keeps it until it is deleted.
	MaxRunSeconds int64
}

type Client interface {
	Validate(ctx context.Context, credentials []byte, project, zone, machineType, image string) error
	CreateInstance(ctx context.Context, credentials []byte, spec Spec) (string, error)
	DeleteInstance(ctx context.Context, credentials []byte, project, zone, name string) error
	StopInstance(ctx context.Context, credentials []byte, project, zone, name string) error
	StartInstance(ctx context.Context, credentials []byte, project, zone, name string) error
	GetInstanceStatus(ctx context.Context, credentials []byte, project, zone, name string) (string, error)
}

type HTTPClient struct {
	computeBase string
	tokenBase   string
	http        *http.Client
}

func New(computeBase, tokenBase string, hc *http.Client) *HTTPClient {
	if computeBase == "" {
		computeBase = "https://compute.googleapis.com/compute/v1"
	}
	if tokenBase == "" {
		tokenBase = "https://oauth2.googleapis.com/token"
	}
	if hc == nil {
		hc = http.DefaultClient
	}
	return &HTTPClient{
		computeBase: strings.TrimRight(computeBase, "/"),
		tokenBase:   tokenBase,
		http:        hc,
	}
}

type serviceAccount struct {
	ClientEmail string `json:"client_email"`
	PrivateKey  string `json:"private_key"`
	TokenURI    string `json:"token_uri"`
}

func parseServiceAccount(credentials []byte) (serviceAccount, *rsa.PrivateKey, error) {
	var sa serviceAccount
	if err := json.Unmarshal(credentials, &sa); err != nil {
		return sa, nil, fmt.Errorf("gcp: credentials are not valid JSON: %w", err)
	}
	if sa.ClientEmail == "" || sa.PrivateKey == "" {
		return sa, nil, errors.New("gcp: credentials are missing client_email or private_key")
	}
	key, err := pemkey.Parse([]byte(sa.PrivateKey))
	if err != nil {
		return sa, nil, fmt.Errorf("gcp: %w", err)
	}
	return sa, key, nil
}

func (c *HTTPClient) accessToken(ctx context.Context, credentials []byte) (string, string, error) {
	sa, key, err := parseServiceAccount(credentials)
	if err != nil {
		return "", "", err
	}
	tokenURL := c.tokenBase
	if sa.TokenURI != "" {
		tokenURL = sa.TokenURI
	}
	now := time.Now()
	assertion, err := jwtsign.SignRS256(key, map[string]any{
		"iss":   sa.ClientEmail,
		"scope": cloudPlatformScope,
		"aud":   tokenURL,
		"iat":   now.Add(-60 * time.Second).Unix(),
		"exp":   now.Add(time.Hour).Unix(),
	})
	if err != nil {
		return "", "", err
	}
	form := url.Values{
		"grant_type": {"urn:ietf:params:oauth:grant-type:jwt-bearer"},
		"assertion":  {assertion},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.http.Do(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", "", fmt.Errorf("gcp token exchange: %s", resp.Status)
	}
	var payload struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&payload); err != nil {
		return "", "", err
	}
	if payload.AccessToken == "" {
		return "", "", errors.New("gcp token exchange: empty token")
	}
	return payload.AccessToken, sa.ClientEmail, nil
}

func (c *HTTPClient) get(ctx context.Context, token, path string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.computeBase+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("gcp %s: %s", path, resp.Status)
	}
	return nil
}

func (c *HTTPClient) Validate(ctx context.Context, credentials []byte, project, zone, machineType, image string) error {
	if project == "" || zone == "" || machineType == "" || image == "" {
		return errors.New("gcp: project, zone, machine type and image are required")
	}
	if !strings.HasPrefix(image, "projects/") {
		return errors.New("gcp: image must be a projects/<project>/global/images/<name> path")
	}
	token, _, err := c.accessToken(ctx, credentials)
	if err != nil {
		return err
	}
	if err := c.get(ctx, token, "/projects/"+url.PathEscape(project)+"/zones/"+url.PathEscape(zone)+"/machineTypes/"+url.PathEscape(machineType)); err != nil {
		return err
	}
	return c.get(ctx, token, "/"+image)
}

type instanceRequest struct {
	Name              string            `json:"name"`
	MachineType       string            `json:"machineType"`
	Disks             []instanceDisk    `json:"disks"`
	NetworkInterfaces []instanceNetwork `json:"networkInterfaces"`
	Metadata          instanceMetadata  `json:"metadata"`
	Labels            map[string]string `json:"labels,omitempty"`
	Scheduling        *instanceSchedule `json:"scheduling,omitempty"`
}

type instanceSchedule struct {
	MaxRunDuration            instanceDuration `json:"maxRunDuration"`
	InstanceTerminationAction string           `json:"instanceTerminationAction"`
}

type instanceDuration struct {
	Seconds int64 `json:"seconds,string"`
}

type instanceDisk struct {
	Boot             bool             `json:"boot"`
	AutoDelete       bool             `json:"autoDelete"`
	InitializeParams instanceDiskInit `json:"initializeParams"`
}

type instanceDiskInit struct {
	SourceImage string `json:"sourceImage"`
}

type instanceNetwork struct {
	Network       string           `json:"network"`
	Subnetwork    string           `json:"subnetwork,omitempty"`
	AccessConfigs []instanceAccess `json:"accessConfigs"`
}

type instanceAccess struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

type instanceMetadata struct {
	Items []instanceMetadataItem `json:"items"`
}

type instanceMetadataItem struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

func (c *HTTPClient) CreateInstance(ctx context.Context, credentials []byte, spec Spec) (string, error) {
	if spec.Project == "" || spec.Zone == "" || spec.MachineType == "" || spec.Image == "" || spec.Name == "" {
		return "", errors.New("gcp: incomplete instance spec")
	}
	token, _, err := c.accessToken(ctx, credentials)
	if err != nil {
		return "", err
	}
	keys := make([]string, 0, len(spec.Metadata))
	for key := range spec.Metadata {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	items := make([]instanceMetadataItem, 0, len(keys))
	for _, key := range keys {
		items = append(items, instanceMetadataItem{Key: key, Value: spec.Metadata[key]})
	}
	network := spec.Network
	if network == "" {
		network = "global/networks/default"
	} else if !strings.Contains(network, "/") {
		network = "global/networks/" + network
	}
	subnet := spec.Subnet
	if subnet != "" && !strings.Contains(subnet, "/") {
		if index := strings.LastIndex(spec.Zone, "-"); index > 0 {
			subnet = "regions/" + spec.Zone[:index] + "/subnetworks/" + subnet
		}
	}
	networkInterface := instanceNetwork{
		Network:       network,
		Subnetwork:    subnet,
		AccessConfigs: []instanceAccess{{Name: "External NAT", Type: "ONE_TO_ONE_NAT"}},
	}
	body := instanceRequest{
		Name:        spec.Name,
		MachineType: "zones/" + spec.Zone + "/machineTypes/" + spec.MachineType,
		Disks: []instanceDisk{{
			Boot:             true,
			AutoDelete:       true,
			InitializeParams: instanceDiskInit{SourceImage: spec.Image},
		}},
		NetworkInterfaces: []instanceNetwork{networkInterface},
		Metadata:          instanceMetadata{Items: items},
		Labels:            spec.Labels,
	}
	if spec.MaxRunSeconds > 0 {
		body.Scheduling = &instanceSchedule{
			MaxRunDuration:            instanceDuration{Seconds: spec.MaxRunSeconds},
			InstanceTerminationAction: "DELETE",
		}
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return "", err
	}
	endpoint := c.computeBase + "/projects/" + url.PathEscape(spec.Project) + "/zones/" + url.PathEscape(spec.Zone) + "/instances"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(string(payload)))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		message, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return "", fmt.Errorf("gcp create instance: %s: %s", resp.Status, strings.TrimSpace(string(message)))
	}
	var created struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&created); err != nil {
		return "", err
	}
	if created.Name == "" {
		return spec.Name, nil
	}
	return created.Name, nil
}

func (c *HTTPClient) DeleteInstance(ctx context.Context, credentials []byte, project, zone, name string) error {
	token, _, err := c.accessToken(ctx, credentials)
	if err != nil {
		return err
	}
	endpoint := c.computeBase + "/projects/" + url.PathEscape(project) + "/zones/" + url.PathEscape(zone) + "/instances/" + url.PathEscape(name)
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, endpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 512))
	if resp.StatusCode == http.StatusNotFound {
		return nil
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("gcp delete instance: %s", resp.Status)
	}
	return nil
}

func (c *HTTPClient) instanceAction(ctx context.Context, credentials []byte, project, zone, name, action string) error {
	token, _, err := c.accessToken(ctx, credentials)
	if err != nil {
		return err
	}
	endpoint := c.computeBase + "/projects/" + url.PathEscape(project) + "/zones/" + url.PathEscape(zone) + "/instances/" + url.PathEscape(name) + "/" + action
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 512))
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("gcp %s instance: %s", action, resp.Status)
	}
	return nil
}

func (c *HTTPClient) StopInstance(ctx context.Context, credentials []byte, project, zone, name string) error {
	return c.instanceAction(ctx, credentials, project, zone, name, "stop")
}

func (c *HTTPClient) StartInstance(ctx context.Context, credentials []byte, project, zone, name string) error {
	return c.instanceAction(ctx, credentials, project, zone, name, "start")
}

// GetInstanceStatus returns the Compute Engine instance status, or NOT_FOUND
// when the instance does not exist.
func (c *HTTPClient) GetInstanceStatus(ctx context.Context, credentials []byte, project, zone, name string) (string, error) {
	token, _, err := c.accessToken(ctx, credentials)
	if err != nil {
		return "", err
	}
	endpoint := c.computeBase + "/projects/" + url.PathEscape(project) + "/zones/" + url.PathEscape(zone) + "/instances/" + url.PathEscape(name)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := c.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 512))
		return "NOT_FOUND", nil
	}
	if resp.StatusCode != http.StatusOK {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 512))
		return "", fmt.Errorf("gcp instance status: %s", resp.Status)
	}
	var payload struct {
		Status string `json:"status"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&payload); err != nil {
		return "", err
	}
	if payload.Status == "" {
		return "UNKNOWN", nil
	}
	return payload.Status, nil
}
