// Package gcp provisions Compute Engine instances with a service account.
package gcp

import (
	"bytes"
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
	// Network is the project's default network when it is empty.
	Network string
	Subnet  string
	// PublicAddress gives the instance an external address. Without one, the network needs Cloud NAT to reach the internet.
	PublicAddress bool
	// DiskGB and DiskType describe the boot disk. Zero values take the size of the image and Compute Engine's standard disk.
	DiskGB   int64
	DiskType string
	// MaxRunSeconds deletes the instance after this time even when nothing
	// else does. Zero keeps it until it is deleted.
	MaxRunSeconds int64
	// Spot makes the instance cheaper. Compute Engine may delete it at any time.
	Spot bool
	// NestedVirtualization lets the instance run virtual machines of its own.
	NestedVirtualization bool
	// Display gives the instance a virtual display. Without one, the desktop of Windows has 640 by 480 pixels and no other mode.
	Display bool
}

// Instance is one machine of ListInstances.
type Instance struct {
	Name      string            `json:"name"`
	Status    string            `json:"status"`
	CreatedAt time.Time         `json:"creationTimestamp"`
	Labels    map[string]string `json:"labels"`
}

type Client interface {
	Validate(ctx context.Context, credentials []byte, project, zone, machineType, image string) error
	// CreateInstance returns the operation that creates the instance. Compute Engine reports a full zone or a used up quota there, not in the answer.
	CreateInstance(ctx context.Context, credentials []byte, spec Spec) (string, error)
	// WaitOperation returns when a zone operation is done, with its error, or when ctx ends. Only an error with a class says that the operation surely failed.
	WaitOperation(ctx context.Context, credentials []byte, project, zone, operation string) error
	// ListInstances returns the zone's instances that have all the labels, whatever their status.
	ListInstances(ctx context.Context, credentials []byte, project, zone string, labels map[string]string) ([]Instance, error)
	DeleteInstance(ctx context.Context, credentials []byte, project, zone, name string) error
	StopInstance(ctx context.Context, credentials []byte, project, zone, name string) error
	StartInstance(ctx context.Context, credentials []byte, project, zone, name string) error
	GetInstanceStatus(ctx context.Context, credentials []byte, project, zone, name string) (string, error)
	// Preempted reports whether Compute Engine took a Spot instance back. It still knows that when the instance is gone.
	Preempted(ctx context.Context, credentials []byte, project, zone, name string) (bool, error)
}

type HTTPClient struct {
	computeBase string
	tokenBase   string
	http        *http.Client
	poll        time.Duration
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
		poll:        2 * time.Second,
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
		return "", "", fmt.Errorf("%w: %w", ErrConfiguration, err)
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
		return "", "", failure("token exchange", resp.Status, resp.StatusCode, nil)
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
	Features          *instanceFeatures `json:"advancedMachineFeatures,omitempty"`
	Display           *instanceDisplay  `json:"displayDevice,omitempty"`
}

type instanceSchedule struct {
	MaxRunDuration            *instanceDuration `json:"maxRunDuration,omitempty"`
	InstanceTerminationAction string            `json:"instanceTerminationAction"`
	ProvisioningModel         string            `json:"provisioningModel,omitempty"`
	OnHostMaintenance         string            `json:"onHostMaintenance,omitempty"`
	AutomaticRestart          *bool             `json:"automaticRestart,omitempty"`
}

type instanceFeatures struct {
	EnableNestedVirtualization bool `json:"enableNestedVirtualization"`
}

type instanceDisplay struct {
	EnableDisplay bool `json:"enableDisplay"`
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
	DiskSizeGB  int64  `json:"diskSizeGb,omitempty,string"`
	DiskType    string `json:"diskType,omitempty"`
}

type instanceNetwork struct {
	Network       string           `json:"network"`
	Subnetwork    string           `json:"subnetwork,omitempty"`
	AccessConfigs []instanceAccess `json:"accessConfigs,omitempty"`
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
	networkInterface := instanceNetwork{Network: network, Subnetwork: subnet}
	if spec.PublicAddress {
		networkInterface.AccessConfigs = []instanceAccess{{Name: "External NAT", Type: "ONE_TO_ONE_NAT"}}
	}
	disk := instanceDiskInit{SourceImage: spec.Image, DiskSizeGB: spec.DiskGB}
	if spec.DiskType != "" {
		disk.DiskType = "zones/" + spec.Zone + "/diskTypes/" + spec.DiskType
	}
	body := instanceRequest{
		Name:        spec.Name,
		MachineType: "zones/" + spec.Zone + "/machineTypes/" + spec.MachineType,
		Disks: []instanceDisk{{
			Boot:             true,
			AutoDelete:       true,
			InitializeParams: disk,
		}},
		NetworkInterfaces: []instanceNetwork{networkInterface},
		Metadata:          instanceMetadata{Items: items},
		Labels:            spec.Labels,
	}
	if spec.MaxRunSeconds > 0 || spec.Spot {
		body.Scheduling = &instanceSchedule{InstanceTerminationAction: "DELETE"}
	}
	if spec.MaxRunSeconds > 0 {
		body.Scheduling.MaxRunDuration = &instanceDuration{Seconds: spec.MaxRunSeconds}
	}
	if spec.Spot {
		body.Scheduling.ProvisioningModel, body.Scheduling.OnHostMaintenance, body.Scheduling.AutomaticRestart = "SPOT", "TERMINATE", new(bool)
	}
	if spec.NestedVirtualization {
		body.Features = &instanceFeatures{EnableNestedVirtualization: true}
	}
	if spec.Display {
		body.Display = &instanceDisplay{EnableDisplay: true}
	}
	var operation struct {
		Name string `json:"name"`
	}
	if err := c.call(ctx, token, http.MethodPost, zonePath(spec.Project, spec.Zone)+"/instances", "create instance", body, &operation); err != nil {
		return "", err
	}
	if operation.Name == "" {
		return "", errors.New("gcp create instance: the answer names no operation")
	}
	return operation.Name, nil
}

func zonePath(project, zone string) string {
	return "/projects/" + url.PathEscape(project) + "/zones/" + url.PathEscape(zone)
}

// call sends one Compute Engine request and decodes its answer. A failure has a class of this package when Google Cloud gives a reason.
func (c *HTTPClient) call(ctx context.Context, token, method, path, action string, body, into any) error {
	var payload io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return err
		}
		payload = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.computeBase+path, payload)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return answerFailure(action, resp)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(into)
}

func (c *HTTPClient) WaitOperation(ctx context.Context, credentials []byte, project, zone, operation string) error {
	token := ""
	for {
		var state struct {
			Status     string `json:"status"`
			HTTPStatus int    `json:"httpErrorStatusCode"`
			Error      struct {
				Errors []struct {
					Code    string `json:"code"`
					Message string `json:"message"`
				} `json:"errors"`
			} `json:"error"`
		}
		var err error
		if token == "" {
			token, _, err = c.accessToken(ctx, credentials)
		}
		if err == nil {
			err = c.call(ctx, token, http.MethodGet, zonePath(project, zone)+"/operations/"+url.PathEscape(operation), "read operation", nil, &state)
		}
		if errors.Is(err, ErrConfiguration) {
			// Google Cloud accepted the operation, and only its result is unknown. An error with a class would say that it failed.
			return fmt.Errorf("gcp wait for operation %s: %v", operation, err)
		}
		if err == nil && state.Status == "DONE" {
			if len(state.Error.Errors) == 0 {
				return nil
			}
			var codes, messages []string
			for _, item := range state.Error.Errors {
				codes = append(codes, item.Code)
				messages = append(messages, item.Code+": "+item.Message)
			}
			return failure("operation", strings.Join(messages, "; "), state.HTTPStatus, codes)
		}
		// The operation goes on when one request for its state fails.
		select {
		case <-ctx.Done():
			return fmt.Errorf("gcp wait for operation %s: %w", operation, errors.Join(ctx.Err(), err))
		case <-time.After(c.poll):
		}
	}
}

func (c *HTTPClient) ListInstances(ctx context.Context, credentials []byte, project, zone string, labels map[string]string) ([]Instance, error) {
	token, _, err := c.accessToken(ctx, credentials)
	if err != nil {
		return nil, err
	}
	filters := make([]string, 0, len(labels))
	for key, value := range labels {
		filters = append(filters, fmt.Sprintf("(labels.%s = %q)", key, value))
	}
	sort.Strings(filters)
	// Without the fields, the answer would carry the startup script of every machine.
	query := url.Values{"fields": {"nextPageToken,items(name,status,creationTimestamp,labels)"}}
	if len(filters) > 0 {
		query.Set("filter", strings.Join(filters, " "))
	}
	instances := []Instance{}
	for {
		var page struct {
			Items         []Instance `json:"items"`
			NextPageToken string     `json:"nextPageToken"`
		}
		if err := c.call(ctx, token, http.MethodGet, zonePath(project, zone)+"/instances?"+query.Encode(), "list instances", nil, &page); err != nil {
			return nil, err
		}
		for _, instance := range page.Items {
			// Callers delete what this returns, so the filter alone is not trusted.
			if hasLabels(instance.Labels, labels) {
				instances = append(instances, instance)
			}
		}
		if page.NextPageToken == "" {
			return instances, nil
		}
		query.Set("pageToken", page.NextPageToken)
	}
}

func hasLabels(have, want map[string]string) bool {
	for key, value := range want {
		if have[key] != value {
			return false
		}
	}
	return true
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

func (c *HTTPClient) Preempted(ctx context.Context, credentials []byte, project, zone, name string) (bool, error) {
	token, _, err := c.accessToken(ctx, credentials)
	if err != nil {
		return false, err
	}
	query := url.Values{
		"filter": {`targetLink eq ".*/instances/` + name + `"`},
		"fields": {"items(operationType)"},
		// The most that one page can have. A machine has only a few operations.
		"maxResults": {"500"},
	}
	var page struct {
		Items []struct {
			OperationType string `json:"operationType"`
		} `json:"items"`
	}
	if err := c.call(ctx, token, http.MethodGet, zonePath(project, zone)+"/operations?"+query.Encode(), "list operations", nil, &page); err != nil {
		return false, err
	}
	for _, operation := range page.Items {
		if operation.OperationType == "compute.instances.preempted" {
			return true, nil
		}
	}
	return false, nil
}
