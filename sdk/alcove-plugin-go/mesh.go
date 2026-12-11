package alcoveplugin

import (
	"context"
	"encoding/json"
)

// MeshPeer is one of the user's other full-trust paired devices (mesh
// capability).
type MeshPeer struct {
	DeviceID  string `json:"device_id"`
	Name      string `json:"name"`
	PublicKey string `json:"public_key"`
	Online    bool   `json:"online"`
}

// MeshFrom is the sender of a mesh.message.
type MeshFrom struct {
	DeviceID  string `json:"device_id"`
	Name      string `json:"name"`
	PublicKey string `json:"public_key"`
}

// MeshMessage is a request mesh.message: the same plugin on another of
// the user's devices sent payload with mesh.send.
type MeshMessage struct {
	From    MeshFrom        `json:"from"`
	Payload json.RawMessage `json:"payload"`
}

// MeshHandler is implemented by plugins holding mesh. The result is the
// sender's reply.
type MeshHandler interface {
	OnMeshMessage(ctx context.Context, m MeshMessage) (any, error)
}

// MeshPeers is mesh.peers: the user's other full-trust paired devices.
func (h *Host) MeshPeers(ctx context.Context) ([]MeshPeer, error) {
	var out struct {
		Peers []MeshPeer `json:"peers"`
	}
	err := h.call(ctx, "mesh.peers", struct{}{}, &out)
	return out.Peers, err
}

// MeshSend is mesh.send: deliver payload to this plugin on deviceID and
// return its reply.
func (h *Host) MeshSend(ctx context.Context, deviceID string, payload any) (json.RawMessage, error) {
	var out struct {
		Reply json.RawMessage `json:"reply"`
	}
	err := h.call(ctx, "mesh.send", map[string]any{"device_id": deviceID, "payload": payload}, &out)
	return out.Reply, err
}
