package instameow

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"go.mau.fi/mautrix-meta/pkg/instameow/directtypes"
	"go.mau.fi/mautrix-meta/pkg/messagix/types"
)

// DirectoryPageError indicates malformed directory data, not a transport
// failure. Callers should not treat a malformed page as an empty mailbox.
type DirectoryPageError struct{}

// The mobile profile response sometimes has no friendship_status. Query
// the relationship directly, preserving missing flags as unknown.
func (c *Client) FetchNativeFriendship(ctx context.Context, user string) (blocked, following, restricted *bool, err error) {
	if !c.HasNativeSession() {
		return nil, nil, nil, ErrNativeSessionMissing
	}
	if !validDirectID(user) {
		return nil, nil, nil, DirectoryPageError{}
	}
	_, body, err := c.makeNativeRequest(ctx, http.MethodGet, "friendships/show/"+user+"/", "", nil, types.NONE)
	if err != nil {
		return nil, nil, nil, err
	}
	var relation struct {
		Blocking   *bool `json:"blocking"`
		Following  *bool `json:"following"`
		Restricted *bool `json:"is_restricted"`
	}
	if json.Unmarshal(body, &relation) != nil {
		return nil, nil, nil, DirectoryPageError{}
	}
	return relation.Blocking, relation.Following, relation.Restricted, nil
}

func (DirectoryPageError) Error() string           { return "invalid Instagram native directory response" }
func (DirectoryPageError) InvalidNativeDirectory() {}

// FetchNativeDirectoryPage never loads the realtime index or updates its
// sequence. Each request folder uses its own REST endpoint for every page.
func (c *Client) FetchNativeDirectoryPage(ctx context.Context, folder, cursor string) ([]*directtypes.Thread, string, error) {
	session := c.GetInstagramNativeSession()
	if session == nil || session.Authorization == "" || c.GetOwnFBID() <= 0 {
		return nil, "", ErrNativeSessionMissing
	}
	var threads []*directtypes.Thread
	var next string
	var err error
	if len(cursor) > 4096 || (cursor != "" && strings.TrimSpace(cursor) == "") {
		return nil, "", DirectoryPageError{}
	}
	if folder == "INBOX" && cursor != "" {
		threads, next, err = c.fetchNativeDirectoryContinuation(ctx, folder, cursor)
		cursor = strings.TrimPrefix(cursor, NativeCursorPrefix)
	} else {
		var body []byte
		switch folder {
		case "INBOX":
			body, err = c.fetchInboxBody(ctx, "inbox", "initial_snapshot")
		case "PENDING", "SPAM":
			// Only the ordinary inbox uses a Pando position. Preserve opaque
			// request cursors, including JSON, spaces and plus signs, exactly.
			path := "direct_v2/pending_inbox/"
			if folder == "SPAM" {
				path = "direct_v2/spam_inbox/"
			}
			query := []string{"visual_message_return_type", "unseen", "persistentBadging", "true", "is_prefetching", "false"}
			if cursor != "" {
				query = append(query, "cursor", cursor)
			}
			_, body, err = c.makeNativeRequest(ctx, http.MethodGet, path, orderedQuery(query...), nil, types.NONE)
		default:
			return nil, "", errors.New("unsupported native directory folder")
		}
		if err == nil {
			threads, next, err = parseDirectorySnapshot(body, session.UserID, c.GetOwnFBID(), folder == "INBOX")
		}
	}
	if err != nil {
		return nil, "", err
	}
	if next != "" && (len(next) > 4096 || strings.TrimSpace(next) == "" || next == cursor) {
		return nil, "", DirectoryPageError{}
	}
	for _, t := range threads {
		// Hidden requests may also be pending. Match ToSlideInfo's
		// precedence, and refuse mismatches instead of relabelling them.
		if t == nil || t.Spam != (folder == "SPAM") || !t.Spam && t.Pending != (folder == "PENDING") {
			return nil, "", DirectoryPageError{}
		}
	}
	return threads, next, nil
}

func parseDirectoryThread(data []byte) (*directtypes.Thread, error) {
	var raw struct {
		directtypes.Thread
		Group *bool `json:"is_group"`
	}
	if json.Unmarshal(data, &raw) != nil || raw.Group == nil || raw.ThreadID == "" ||
		raw.ThreadV2ID == "" || raw.MessagingThreadKey <= 0 || raw.HasOlder && raw.OldestCursor == "" {
		return nil, DirectoryPageError{}
	}
	raw.IsGroup = *raw.Group
	return &raw.Thread, nil
}

func parseDirectorySnapshot(data []byte, self string, fbid int64, requireViewer bool) ([]*directtypes.Thread, string, error) {
	var raw struct {
		Viewer *directtypes.User `json:"viewer"`
		Inbox  struct {
			Threads []json.RawMessage `json:"threads"`
			Older   *bool             `json:"has_older"`
			Cursor  json.RawMessage   `json:"oldest_cursor"`
		} `json:"inbox"`
	}
	if json.Unmarshal(data, &raw) != nil || raw.Inbox.Threads == nil || requireViewer && raw.Viewer == nil {
		return nil, "", DirectoryPageError{}
	}
	var next string
	if raw.Inbox.Cursor != nil && json.Unmarshal(raw.Inbox.Cursor, &next) != nil {
		return nil, "", DirectoryPageError{}
	}
	// Some request pages carry only oldest_cursor (null on the final
	// page). An absent page contract is never an empty terminal page.
	if raw.Inbox.Older == nil && (requireViewer || raw.Inbox.Cursor == nil) ||
		raw.Inbox.Older != nil && *raw.Inbox.Older && next == "" {
		return nil, "", DirectoryPageError{}
	}
	if v := raw.Viewer; v != nil && (strconv.FormatInt(v.PK, 10) != self ||
		(v.InteropMessagingUserFBID != 0 || requireViewer) && v.InteropMessagingUserFBID != fbid) {
		return nil, "", DirectoryPageError{}
	}
	threads := make([]*directtypes.Thread, 0, len(raw.Inbox.Threads))
	for _, item := range raw.Inbox.Threads {
		t, err := parseDirectoryThread(item)
		if err != nil {
			return nil, "", err
		}
		threads = append(threads, t)
	}
	if raw.Inbox.Older == nil || *raw.Inbox.Older {
		return threads, next, nil
	}
	return threads, "", nil
}

func parseDirectoryContinuation(data []byte) ([]*directtypes.Thread, string, error) {
	var page directtypes.PandoInbox
	var presence struct {
		Threads struct {
			PageInfo struct {
				Older *bool `json:"has_previous_page"`
			} `json:"page_info"`
		} `json:"threads"`
	}
	if json.Unmarshal(data, &page) != nil || page.Threads.Edges == nil ||
		json.Unmarshal(data, &presence) != nil || presence.Threads.PageInfo.Older == nil ||
		page.Threads.PageInfo.HasPreviousPage && page.Threads.PageInfo.StartCursor == "" {
		return nil, "", DirectoryPageError{}
	}
	for _, edge := range page.Threads.Edges {
		if _, err := parseDirectoryThread([]byte(edge.Node.FullJSONThreadDict)); err != nil {
			return nil, "", err
		}
	}
	return page.Parse()
}

func parseNativeProfile(body []byte, igid string) (*directtypes.User, *bool, *bool, *bool, error) {
	var raw struct {
		User *directtypes.User `json:"user"`
	}
	var flags struct {
		User struct {
			Verified *bool `json:"is_verified"`
			Status   struct {
				Following  *bool `json:"following"`
				Restricted *bool `json:"is_restricted"`
			} `json:"friendship_status"`
		} `json:"user"`
	}
	if json.Unmarshal(body, &raw) != nil || raw.User == nil || strconv.FormatInt(raw.User.PK, 10) != igid ||
		json.Unmarshal(body, &flags) != nil {
		return nil, nil, nil, nil, DirectoryPageError{}
	}
	return raw.User, flags.User.Verified, flags.User.Status.Following, flags.User.Status.Restricted, nil
}
