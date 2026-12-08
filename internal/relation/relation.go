package relation

import (
	"bytes"
	"cmp"
	"slices"
	"strings"
	"time"

	"bonfire-api/internal/user"

	"github.com/google/uuid"
)

const (
	MaxFriends          = 1000
	MaxOutgoingPendings = 200
	MaxIncomingPendings = 200
	MaxRelations        = MaxFriends + MaxOutgoingPendings + MaxIncomingPendings
)

type Relation struct {
	User1ID uuid.UUID
	User2ID uuid.UUID
	ActorID uuid.UUID
	Type    Type
	Since   time.Time
}

func New(
	user1ID,
	user2ID,
	actorID uuid.UUID,
	relType Type,
	since time.Time,
) *Relation {
	return &Relation{
		User1ID: user1ID,
		User2ID: user2ID,
		ActorID: actorID,
		Since:   since.UTC(),
		Type:    relType,
	}
}

func NewPending(
	user1ID,
	user2ID,
	actorID uuid.UUID,
	since time.Time,
) *Relation {
	return New(
		user1ID,
		user2ID,
		actorID,
		TypePending,
		since,
	)
}

func NewFriends(
	user1ID,
	user2ID,
	actorID uuid.UUID,
	since time.Time,
) *Relation {
	return New(
		user1ID,
		user2ID,
		actorID,
		TypeFriend,
		since,
	)
}

func Reconstitute(
	user1ID,
	user2ID,
	actorID uuid.UUID,
	relType Type,
	since time.Time,
) *Relation {
	return &Relation{
		User1ID: user1ID,
		User2ID: user2ID,
		ActorID: actorID,
		Since:   since,
		Type:    relType,
	}
}

func (r *Relation) IsPending() bool { return r.Type.IsPending() }
func (r *Relation) IsFriend() bool  { return r.Type.IsFriend() }

func (r *Relation) IsActor(userID uuid.UUID) bool {
	return r.ActorID == userID
}

func (r *Relation) IsPendingActor(userID uuid.UUID) bool {
	return r.IsPending() && r.IsActor(userID)
}

func (r *Relation) IsFriendActor(userID uuid.UUID) bool {
	return r.IsFriend() && r.IsActor(userID)
}

func (r *Relation) IsParticipant(userID uuid.UUID) bool {
	return userID == r.User1ID || userID == r.User2ID
}

func (r *Relation) PeerID(userID uuid.UUID) uuid.UUID {
	if r.User1ID == userID {
		return r.User2ID
	}
	return r.User1ID
}

func (r *Relation) Request(actorID uuid.UUID, since time.Time) {
	r.Type = TypePending
	r.ActorID = actorID
	r.Since = since.UTC()
}

func (r *Relation) Accept(actorID uuid.UUID, since time.Time) {
	r.Type = TypeFriend
	r.ActorID = actorID
	r.Since = since.UTC()
}

type DTO struct {
	PeerID  uuid.UUID `json:"peerId"`
	ActorID uuid.UUID `json:"actorId"`
	Type    Type      `json:"type"`
	Since   time.Time `json:"since"`
}

func NewDTO(r *Relation, userID uuid.UUID) DTO {
	return DTO{
		PeerID:  r.PeerID(userID),
		ActorID: r.ActorID,
		Type:    r.Type,
		Since:   r.Since,
	}
}

func NewDTOs(relations []*Relation, userID uuid.UUID) []DTO {
	dtos := make([]DTO, len(relations))
	for i, r := range relations {
		dtos[i] = NewDTO(r, userID)
	}
	return dtos
}

func ExtractPeerIDs(actorID uuid.UUID, rels []*Relation) []uuid.UUID {
	if len(rels) == 0 {
		return nil
	}

	peerIDs := make([]uuid.UUID, 0, len(rels))
	for _, rel := range rels {
		if rel == nil {
			continue
		}

		switch actorID {
		case rel.User1ID:
			peerIDs = append(peerIDs, rel.User2ID)
		case rel.User2ID:
			peerIDs = append(peerIDs, rel.User1ID)
		}
	}

	if len(peerIDs) == 0 {
		return nil
	}

	return peerIDs
}

func SortIDs(ids []uuid.UUID, users map[uuid.UUID]*user.User) {
	slices.SortFunc(ids, func(aID, bID uuid.UUID) int {
		uA := users[aID]
		uB := users[bID]

		var nameA, nameB string
		if uA != nil {
			if dn := uA.DisplayName; dn != "" {
				nameA = strings.ToLower(dn)
			} else {
				nameA = strings.ToLower(uA.Username)
			}
		}
		if uB != nil {
			if dn := uB.DisplayName; dn != "" {
				nameB = strings.ToLower(dn)
			} else {
				nameB = strings.ToLower(uB.Username)
			}
		}

		if c := cmp.Compare(nameA, nameB); c != 0 {
			return c
		}

		return bytes.Compare(aID[:], bID[:])
	})
}

func sortIDPair(id1, id2 uuid.UUID) (uuid.UUID, uuid.UUID) {
	if bytes.Compare(id1[:], id2[:]) < 0 {
		return id1, id2
	}
	return id2, id1
}

func countAtLimit(count int) bool {
	return count >= MaxRelations
}
