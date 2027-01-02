package cloudapi

import "context"

// ScopeRelease authorizes a CLI to configure signing and connect stores. Existing device tokens never gain it.
const ScopeRelease Scope = "release"

// ProjectRequest previews a project until Commit pins the revision the owner authorized.
type ProjectRequest struct {
	Correction *ReviewCorrection `json:"correction,omitempty"`
	// UploadBuild selects an existing signed iOS candidate pinned by Commit. It cannot change the release connection.
	UploadBuild  string        `json:"upload_build,omitempty"`
	RepositoryID string        `json:"repository_id"`
	AppDir       string        `json:"app_dir,omitempty"`
	Target       string        `json:"target"`
	Commit       string        `json:"commit,omitempty"`
	Apple        *AppleSigning `json:"apple,omitempty"`
	Android      *UploadKey    `json:"android,omitempty"`
	Publish      *StoreGrant   `json:"publish,omitempty"`
}

type ReviewCorrection struct {
	Video   *ReviewVideo `json:"video,omitempty"`
	Build   string       `json:"build"`
	Notes   string       `json:"notes"`
	Confirm bool         `json:"confirm"`
}

type AppleSigning struct {
	Certificate []byte            `json:"certificate,omitempty"`
	Password    string            `json:"password,omitempty"`
	Profiles    map[string][]byte `json:"profiles,omitempty"`
}

type UploadKey struct {
	File        []byte `json:"file"`
	Password    string `json:"password"`
	Alias       string `json:"alias,omitempty"`
	KeyPassword string `json:"key_password,omitempty"`
}

type StoreGrant struct {
	Key    []byte `json:"key"`
	Locale string `json:"locale,omitempty"`
	Notes  string `json:"notes,omitempty"`
}

type Project struct {
	Transfer            *VideoTransfer    `json:"video_transfer,omitempty"`
	ReviewState         string            `json:"review_state,omitempty"`
	UploadState         string            `json:"upload_state,omitempty"`
	PublishingAvailable bool              `json:"publishing_available"`
	BuildNumber         int               `json:"build_number"`
	Identifier          string            `json:"identifier"`
	Directory           string            `json:"directory"`
	Commit              string            `json:"commit"`
	Tag                 string            `json:"tag"`
	Pool                Pool              `json:"pool"`
	Profiles            map[string]string `json:"profiles,omitempty"`
	SigningAvailable    bool              `json:"signing_available"`
	Ready               bool              `json:"ready"`
	Automatic           bool              `json:"automatic"`
}

func (c *Client) ConnectProject(ctx context.Context, workspace string, in ProjectRequest) (Project, error) {
	return post[Project](ctx, c, in, "workspaces", workspace, "projects")
}

// ReviewVideo describes the selected local file. Only the CLI sends its bytes to Apple's signed destinations.
type ReviewVideo struct {
	Size      int64  `json:"size"`
	Checksum  string `json:"checksum"`
	Extension string `json:"extension"`
	Phase     string `json:"phase"`
}

type VideoTransfer struct {
	State      string      `json:"state"`
	Operations []VideoPart `json:"operations,omitempty"`
}

type VideoPart struct {
	Method         string        `json:"method"`
	URL            string        `json:"url"`
	Offset         int64         `json:"offset"`
	Length         int64         `json:"length"`
	RequestHeaders []VideoHeader `json:"requestHeaders"`
}
type VideoHeader struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}
