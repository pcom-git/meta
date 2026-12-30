package instameow

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"go.mau.fi/mautrix-meta/pkg/instameow/directtypes"
	"go.mau.fi/mautrix-meta/pkg/messagix/types"
)

var ErrNativePinMetadata = errors.New("missing or ambiguous native pinned message metadata")

func validDirectID(id string) bool {
	return len(id) > 0 && len(id) <= 40 && id[0] != '0' && strings.Trim(id, "0123456789") == ""
}

// SetNativeThreadAdmin uses the same IG user array encoding as add_user.
// A successful REST status acknowledges the request. Verify the new role
// against the same thread's admin_user_ids before reporting the new state.
func (c *Client) SetNativeThreadAdmin(ctx context.Context, threadID, userID string, admin bool) error {
	if !c.HasNativeSession() {
		return ErrNativeSessionMissing
	}
	if !validDirectID(threadID) || !validDirectID(userID) {
		return errors.New("invalid native thread or user ID")
	}
	action := "remove_admins"
	if admin {
		action = "add_admins"
	}
	users, _ := json.Marshal([]string{userID})
	return c.makeNativeThreadAction(ctx, threadID, action, "user_ids", string(users))
}

// SetNativeMessagePinned addresses a single Direct item. The item context
// is the original message's context, not a newly generated operation ID.
func (c *Client) SetNativeMessagePinned(ctx context.Context, threadID string, target *directtypes.ItemRef, pinned bool) error {
	if !c.HasNativeSession() {
		return ErrNativeSessionMissing
	}
	if !validDirectID(threadID) || target == nil || !validDirectID(target.ItemID) || target.ClientContext == "" {
		return errors.New("invalid native message pin target")
	}
	action := "unpin_message"
	if pinned {
		action = "pin_message"
	}
	return c.makeNativeThreadAction(ctx, threadID, action, action+"_item_id", target.ItemID, "client_context", target.ClientContext)
}

type nativeMessagePins []struct {
	MessageID string `json:"message_id"`
	ItemID    string `json:"item_id"`
	Deleted   bool   `json:"is_deleted_for_self"`
}

func (p *nativeMessagePins) UnmarshalJSON(data []byte) error {
	// Direct explicitly uses null when the last pin has been removed.
	// An omitted field leaves p nil and cannot authorize a mutation.
	if string(data) == "null" {
		*p = nativeMessagePins{}
		return nil
	}
	type list nativeMessagePins
	return json.Unmarshal(data, (*list)(p))
}

// FetchNativeMessagePins returns the observed message ID -> item ID pairs
// and the containing thread identity. Missing metadata is never an empty set.
func (c *Client) FetchNativeMessagePins(ctx context.Context, threadID string) (*directtypes.Thread, map[string]string, error) {
	if !c.HasNativeSession() {
		return nil, nil, ErrNativeSessionMissing
	}
	if !validDirectID(threadID) {
		return nil, nil, ErrNativePinMetadata
	}
	_, body, err := c.makeNativeRequest(ctx, http.MethodGet, "direct_v2/threads/"+threadID+"/", orderedQuery(
		"limit", "20", "visual_message_return_type", "unseen", "igd_request_log_tracking_id", uuid.NewString(),
	), nil, types.NONE)
	if err != nil {
		return nil, nil, err
	}
	var raw struct {
		Thread *struct {
			directtypes.Thread
			Metadata nativeMessagePins `json:"pinned_messages_metadata"`
		} `json:"thread"`
	}
	if err = json.Unmarshal(body, &raw); err != nil {
		return nil, nil, err
	}
	t := raw.Thread
	if t == nil || t.Metadata == nil || t.ThreadID != threadID || !validDirectID(t.ThreadV2ID) || t.MessagingThreadKey <= 0 {
		return nil, nil, ErrNativePinMetadata
	}
	pins := make(map[string]string, len(t.Metadata))
	items := make(map[string]bool, len(t.Metadata))
	for _, v := range t.Metadata {
		if !validDirectID(v.ItemID) || v.MessageID == "" || v.Deleted || pins[v.MessageID] != "" || items[v.ItemID] {
			return nil, nil, ErrNativePinMetadata
		}
		pins[v.MessageID] = v.ItemID
		items[v.ItemID] = true
	}
	return &t.Thread, pins, nil
}
