package instameow

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"go.mau.fi/mautrix-meta/pkg/instameow/directtypes"
	"go.mau.fi/mautrix-meta/pkg/messagix/cookies"
	"go.mau.fi/mautrix-meta/pkg/messagix/types"
)

func TestNativeInboxMalformedPreview(t *testing.T) {
	for _, preview := range []string{
		`null`,
		`{"message_id":"x","user_id":8,"item_type":"text","mentioned_entities":[null]}`,
		`{"message_id":"x","user_id":8,"item_type":"text","reactions":{"emojis":[null]}}`,
	} {
		var thread directtypes.Thread
		raw := `{"thread_id":"90001","thread_v2_id":"71","messaging_thread_key":120,"is_group":false,"users":[{"pk":8,"interop_messaging_user_fbid":88}],"items":[` + preview + `]}`
		if err := json.Unmarshal([]byte(raw), &thread); err != nil {
			t.Fatal(err)
		}
		viewer := &directtypes.User{PK: 9, InteropMessagingUserFBID: 99}
		page := nativeThreadList(t.Context(), []*directtypes.Thread{&thread}, viewer, "")
		if len(page.Edges) != 1 || page.Edges[0].Node.ID != "71" || page.Edges[0].Node.AsIGDirectThread.SlideMessages != nil {
			t.Fatal("malformed preview must leave the thread usable without claiming an empty history")
		}
	}
}

func TestNativeThreadPageRequiresExplicitEnd(t *testing.T) {
	for _, tc := range []struct {
		info  string
		valid bool
	}{
		{"", false},
		{`,"page_info":{}`, false},
		{`,"page_info":{"has_previous_page":null}`, false},
		{`,"page_info":{"has_previous_page":true}`, false},
		{`,"page_info":{"has_previous_page":false}`, true},
	} {
		c := NewClient(ClientParams{Cookies: &cookies.Cookies{Platform: types.Instagram}, SeqID: 10,
			NativeSession: &types.InstagramNativeSession{UserID: "9", Authorization: "fixture"}})
		c.http.SetTransportOverride(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return mobileLoginTestResponse(r, 200, http.Header{}, `{"data":{"ig_direct_get_thread_and_messages":{"paginated_message_list":{"edges":[]`+tc.info+`}}}}`), nil
		}))
		_, next, err := c.FetchThreadPage(t.Context(), "90001", "45")
		if next != "" || tc.valid && err != nil || !tc.valid && !errors.Is(err, DirectoryPageError{}) {
			t.Fatalf("page info %q: cursor %q error %v", tc.info, next, err)
		}
	}
}

func TestNativeDirectoryPresence(t *testing.T) {
	const thread = `{"thread_id":"90001","thread_v2_id":"71","messaging_thread_key":120,"is_group":false,"pending":true}`
	snapshot := fmt.Sprintf(`{"viewer":{"pk":9,"interop_messaging_user_fbid":99},"inbox":{"threads":[%s],"has_older":true,"oldest_cursor":"second"}}`, thread)
	threads, next, err := parseDirectorySnapshot([]byte(snapshot), "9", 99, true)
	if err != nil || next != "second" || len(threads) != 1 || threads[0].IsGroup || !threads[0].Pending {
		t.Fatal(threads, next, err)
	}
	for _, bad := range []string{
		strings.Replace(snapshot, `"pk":9`, `"pk":8`, 1),
		strings.Replace(snapshot, `"interop_messaging_user_fbid":99`, `"interop_messaging_user_fbid":88`, 1),
		strings.Replace(snapshot, `"is_group":false,`, "", 1),
		strings.Replace(snapshot, `"has_older":true,`, "", 1),
		strings.Replace(snapshot, `"second"`, `""`, 1),
		strings.Replace(snapshot, thread, "null", 1),
	} {
		if _, _, err = parseDirectorySnapshot([]byte(bad), "9", 99, true); err == nil {
			t.Fatal("malformed native snapshot accepted", bad)
		}
	}
	page := fmt.Sprintf(`{"threads":{"edges":[{"node":{"full_json_thread_dict":%q}}],"page_info":{"has_previous_page":true,"start_cursor":"third"}}}`, thread)
	threads, next, err = parseDirectoryContinuation([]byte(page))
	if err != nil || len(threads) != 1 || next != "third" || !threads[0].Pending {
		t.Fatal(threads, next, err)
	}
	for _, bad := range []string{
		`{}`,
		`{"threads":{"edges":null,"page_info":{"has_previous_page":false}}}`,
		`{"threads":{"edges":[],"page_info":{}}}`,
		`{"threads":{"edges":[{"node":{}}],"page_info":{"has_previous_page":false}}}`,
		`{"threads":{"edges":[],"page_info":{"has_previous_page":true}}}`,
	} {
		if _, _, err = parseDirectoryContinuation([]byte(bad)); err == nil {
			t.Fatal("malformed native continuation accepted", bad)
		}
	}
}

func TestNativeProfilePresence(t *testing.T) {
	const data = `{"user":{"pk":8,"is_verified":false,"friendship_status":{"blocking":false,"following":true}}}`
	u, verified, following, restricted, err := parseNativeProfile([]byte(data), "8")
	if err != nil || u == nil || u.FriendshipStatus == nil || u.FriendshipStatus.Blocking == nil || *u.FriendshipStatus.Blocking ||
		verified == nil || *verified || following == nil || !*following || restricted != nil {
		t.Fatal(u, verified, following, restricted, err)
	}
	if _, _, _, _, err = parseNativeProfile([]byte(data), "9"); err == nil {
		t.Fatal("accepted mismatched native profile")
	}
}
