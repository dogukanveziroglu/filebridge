package wire

import "time"

// Volume is a folder of a connection that this computer shows as a folder of its own. See docs/design/volumes.md.
type Volume struct {
	ID         string `json:"id"` // "v_" and 12 characters, like that of a connection
	Connection string `json:"connection"`
	Path       string `json:"path"` // of the folder in the connection
	Name       string `json:"name"`
	Place      string `json:"place"` // the folder on this computer, without links on the way, or a drive such as S: on Windows
	// NetworkPath is another path of the same, such as \\filebridge\NAS, for programs that do not see the drive. Only a volume that is mounted has
	// one, and only on Windows.
	NetworkPath string        `json:"network_path,omitempty"`
	ReadOnly    bool          `json:"read_only"`
	AtStart     bool          `json:"at_start"`
	State       VolumeState   `json:"state"`
	Reason      *ErrorPayload `json:"reason"`   // why it is VolumeOff, if it was not the user, or VolumeWaiting
	Warnings    []string      `json:"warnings"` // the last 20 different ones since the mount
	Space       *Space        `json:"space"`    // null as long as nobody has asked
	CreatedAt   time.Time     `json:"created_at"`
}

// VolumeState says whether programs can use a volume.
type VolumeState string

// The states of a volume.
const (
	VolumeOff      VolumeState = "off"
	VolumeStarting VolumeState = "starting"
	VolumeOn       VolumeState = "on" // and something has answered since it was mounted
	// VolumeWaiting is mounted too, but the server does not answer or wants something from the user. Without a reason, nobody has heard from
	// it yet. It is looked up each time and never stored.
	VolumeWaiting  VolumeState = "waiting"
	VolumeStopping VolumeState = "stopping" // until the system does not have the mount any more
)

// NewVolume is the body of POST /v1/volumes. Without a name or a place, the engine chooses one. If ReadOnly is false, programs can save
// there; cannot_write if the connection cannot do that.
type NewVolume struct {
	Connection string `json:"connection"`
	Path       string `json:"path"`
	Name       string `json:"name"`
	Place      string `json:"place"`
	ReadOnly   bool   `json:"read_only"`
	AtStart    bool   `json:"at_start"`
}

// VolumeChange is the body of PATCH /v1/volumes/{id}. What is null stays. Only AtStart can change while the volume is not off.
type VolumeChange struct {
	Name     *string `json:"name"`
	Place    *string `json:"place"`
	ReadOnly *bool   `json:"read_only"`
	AtStart  *bool   `json:"at_start"`
}

// Unmount is the body of POST /v1/volumes/{id}/unmount. With Force, the folder goes also while programs use it.
type Unmount struct {
	Force bool `json:"force"`
}

// RemovedVolume is the data of EventVolumeRemoved.
type RemovedVolume struct {
	ID string `json:"id"`
}

// Space is how much room there is at a server, in bytes. What nobody knows is null.
type Space struct {
	Total *int64 `json:"total"`
	Free  *int64 `json:"free"`
}

// Program is one that uses the folder of a volume.
type Program struct {
	PID  int    `json:"pid"`
	Name string `json:"name"`
}

// VolumeSupport says whether this computer can show volumes.
type VolumeSupport struct {
	Problem *ErrorPayload `json:"problem"` // CodeMountUnavailable, or null
	Folder  string        `json:"folder"`  // in which a volume is if nobody names another place
	// OnlyRead says for people why programs can save in no folder of this computer, or nothing.
	OnlyRead string `json:"only_read"`
	// ClosesFiles says that an unmount with force ends what programs have open there. Otherwise they keep it until they close it.
	ClosesFiles bool `json:"closes_files"`
	// MakesFolders says that the place of a volume has to be one where nothing is yet, because the engine makes every folder itself.
	MakesFolders bool `json:"makes_folders"`
	// Drives are the letters that a new volume can get, such as S:, on a system where a volume is a drive, with the one first that it gets if nobody
	// names one. It is null where a volume is a folder.
	Drives []string `json:"drives"`
}

// The names of the events about volumes, see EventTransfer. The data of EventVolume is a Volume.
const (
	EventVolume        = "volume"
	EventVolumeRemoved = "volume_removed"
)
