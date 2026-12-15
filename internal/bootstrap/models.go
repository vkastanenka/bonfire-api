package bootstrap

import (
	"bonfire-api/internal/gateway"
	"bonfire-api/internal/user"

	"github.com/google/uuid"
)

type Peer struct {
	User     *user.Public
	Presence gateway.Presence
}

func NewPeer(u *user.Public, p gateway.Presence) *Peer {
	if u == nil {
		return nil
	}
	return &Peer{
		User:     u,
		Presence: p,
	}
}

func NewPeers(users []*user.Public, presences map[uuid.UUID]gateway.Presence) []*Peer {
	if len(users) == 0 {
		return nil
	}

	peers := make([]*Peer, 0, len(users))
	for _, u := range users {
		if u == nil {
			continue
		}
		peers = append(peers, NewPeer(u, presences[u.ID]))
	}

	if len(peers) == 0 {
		return nil
	}

	return peers
}

type PeerDTO struct {
	User     user.PublicDTO   `json:"user"`
	Presence gateway.Presence `json:"presence"`
}

func NewPeerDTO(p *Peer) PeerDTO {
	return PeerDTO{
		User:     user.NewPublicDTO(p.User),
		Presence: p.Presence,
	}
}

func NewPeerDTOs(peers []*Peer) []PeerDTO {
	out := make([]PeerDTO, len(peers))
	for i, p := range peers {
		out[i] = NewPeerDTO(p)
	}
	return out
}
