package instameow

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/bridgev2"

	"go.mau.fi/mautrix-meta/pkg/messagix/bloks"
	"go.mau.fi/mautrix-meta/pkg/messagix/cookies"
	"go.mau.fi/mautrix-meta/pkg/messagix/httpclient"
	"go.mau.fi/mautrix-meta/pkg/messagix/types"
	"go.mau.fi/mautrix-meta/pkg/messagix/useragent"
)

func TestNativeProfileStepAfterExactCAA(t *testing.T) {
	for _, tc := range []struct{ name, expected, choose, want string }{
		{"first", "", "primary", "111"}, {"second", "", "linked", "222"},
		{"restricted", "222", "linked", "222"}, {"bound", "111", "", "111"},
		{"other", "333", "linked", ""}, {"unknown", "", "stranger", ""},
		{"wrong_id", "", "linked", ""}, {"wrong_name", "", "linked", ""},
		{"unavailable", "", "linked", ""}, {"rotated", "", "linked", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			jar := &cookies.Cookies{Platform: types.Instagram}
			jar.UpdateValues(nil)
			c := NewClient(ClientParams{Cookies: jar, Log: zerolog.Nop()})
			auth := func(id string) string {
				return "Bearer IGT:2:" + base64.StdEncoding.EncodeToString([]byte(`{"sessionid":"`+id+`:fixture","ds_user_id":"`+id+`"}`))
			}
			headers, _ := json.Marshal(map[string]string{"IG-Set-Authorization": auth("111")})
			login, _ := json.Marshal(instagramCAALoginResponse{Headers: string(headers), LoginResponse: `{"logged_in_user":{"pk":111,"username":"primary"}}`})
			c.mobileLogin = &mobileLoginState{DeviceID: "device", PhoneID: "phone", CSRFToken: "test", AdvertisingID: "ad", AndroidDeviceID: "android-0123456789abcdef"}
			c.caaLogin = &instagramCAALoginState{Mobile: c.mobileLogin, Browser: &bloks.Browser{State: bloks.StateSuccess, LoginData: string(login)}}
			if _, err := c.DoInstagramCAALoginStepsExactAccount(t.Context(), nil, "primary", ""); err != nil {
				t.Fatal(err)
			}
			var switches int
			c.http.HTTP.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host != "i.instagram.com" || r.Header.Get("Authorization") != auth("111") {
					t.Fatal("unexpected profile request")
				}
				switch r.URL.Path {
				case "/api/v1/fxcal/get_sso_accounts/":
					if tc.name == "unavailable" {
						return mobileLoginTestResponse(r, 503, http.Header{}, "{}"), nil
					}
					return mobileLoginTestResponse(r, 200, http.Header{}, `{"result":[{"token":{"account_type":"Instagram"},"connected_accounts":[{"is_sso_enabled":true,"user":{"pk":222,"username":"linked"}},{"is_sso_enabled":false,"user":{"pk":333,"username":"unavailable"}}]}]}`), nil
				case "/api/v1/fxcal/sso_login/":
					switches++
					if r.FormValue("pk") != "222" {
						t.Fatal("wrong target")
					}
					id, name := "222", "linked"
					if tc.name == "wrong_id" {
						id = "444"
					}
					if tc.name == "wrong_name" {
						name = "other"
					}
					return mobileLoginTestResponse(r, 200, http.Header{"Ig-Set-Authorization": {auth(id)}}, `{"status":"ok","logged_in_user":{"pk":"`+id+`","username":"`+name+`"}}`), nil
				default:
					t.Fatal("unexpected request")
					return nil, nil
				}
			})
			step, selectProfile, err := c.InstagramNativeProfileStep(t.Context(), tc.expected)
			if tc.name == "bound" {
				if err != nil || step != nil || selectProfile != nil {
					t.Fatal("already-bound primary offered choice")
				}
				return
			}
			if tc.name == "other" || tc.name == "unavailable" {
				if err == nil || step != nil || switches != 0 {
					t.Fatal("accepted unrelated binding")
				}
				return
			}
			if err != nil || step == nil || step.StepID != "fi.mau.meta.instagram.account_manager" || selectProfile == nil {
				t.Fatalf("profile: %v", err)
			}
			if tc.expected != "" && len(step.UserInputParams.Fields[0].Options) != 1 {
				t.Fatal("bound choice exposed another profile")
			}
			if tc.name == "rotated" {
				c.ClearInstagramCAALoginState()
			}
			id, err := selectProfile(t.Context(), tc.choose)
			if id != tc.want || (err == nil) != (tc.want != "") || switches > 1 || tc.name == "unknown" && switches != 0 {
				t.Fatalf("id=%q err=%v switches=%d", id, err, switches)
			}
			if id != "" && (c.GetInstagramNativeSession().UserID != id || jar.Get(cookies.IGCookieDSUserID) != id) {
				t.Fatal("identity not switched")
			}
		})
	}
}

func TestNativeProfileDiscoveryRejectsIncompleteResults(t *testing.T) {
	for _, body := range []string{`{}`, `{"result":null}`, `{"status":"fail","result":[]}`, `{"result":[{"token":{"account_type":"Instagram"}}]}`, `{"result":[{}]}`} {
		if _, err := parseInstagramAccountManagerAccounts([]byte(body), "111", "primary"); err == nil {
			t.Fatal("incomplete discovery silently selected the primary")
		}
	}
	if accounts, err := parseInstagramAccountManagerAccounts([]byte(`{"result":[]}`), "111", "primary"); err != nil || len(accounts) != 1 {
		t.Fatal("explicitly empty discovery lost the primary")
	}
}

func TestNativeApprovalHTTP5xx(t *testing.T) {
	for _, status := range []int{400, 502, 503} {
		jar := &cookies.Cookies{Platform: types.Instagram}
		jar.UpdateValues(nil)
		c := NewClient(ClientParams{Cookies: jar, Log: zerolog.Nop()})
		c.http.SetSingleDispatch(true)
		c.caaLogin = &instagramCAALoginState{Browser: &bloks.Browser{State: bloks.StateAFADPageWaiting}}
		c.http.HTTP.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return mobileLoginTestResponse(r, status, http.Header{}, `{"status":"fail"}`), nil
		})
		_, err := c.makeMobileLoginRequest(t.Context(), &mobileLoginState{}, instagramMobileAPIBase+"fixture", http.Header{}, nil)
		if err == nil || errors.Is(err, httpclient.ErrPageInternalServerError) != (status >= 500) {
			t.Fatalf("status=%d err=%v", status, err)
		}
	}
}

func TestInstagramCAALoginUsesClientLoggerWithoutContextLogger(t *testing.T) {
	var output bytes.Buffer
	logger := zerolog.New(&output).Level(zerolog.DebugLevel)
	browser, err := bloks.NewBrowser(&bloks.BrowserConfig{Platform: types.Instagram})
	if err != nil {
		t.Fatalf("failed to create Bloks browser: %v", err)
	}
	browser.State = bloks.StateEmailPasswordPage
	client := &Client{
		log: &logger,
		caaLogin: &instagramCAALoginState{
			Browser: browser,
		},
	}

	step, err := client.DoInstagramCAALoginSteps(context.Background(), map[string]string{})
	if err != nil {
		t.Fatalf("DoInstagramCAALoginSteps returned error: %v", err)
	}
	if step == nil || step.Type != bridgev2.LoginStepTypeUserInput {
		t.Fatalf("expected credential input step, got %#v", step)
	}
	logOutput := output.String()
	if !strings.Contains(logOutput, `"message":"Executing login step"`) ||
		!strings.Contains(logOutput, `"cur_state":"enter-email-and-password-page"`) {
		t.Fatalf("CAA state was not written through the client logger: %s", logOutput)
	}
}

func TestInstagramCAAValueSkipsEmptyDuplicates(t *testing.T) {
	newAACVariable := func(value string) *bloks.BloksVariable {
		script := &bloks.BloksTreeScript{}
		if err := script.Parse(`(bk.action.ref.Make "` + value + `")`); err != nil {
			t.Fatalf("failed to parse AAC fixture: %v", err)
		}
		return &bloks.BloksVariable{
			Info: bloks.BloksDatumInfo{
				Name:          "CAA_ACCOUNT_ACCESS_CONTEXT:aac",
				InitialScript: script,
			},
		}
	}
	bundle := &bloks.BloksBundle{}
	bundle.Layout.Payload.Variables = []*bloks.BloksVariable{
		newAACVariable(""),
		newAACVariable("current-aac"),
	}

	if got := instagramCAAValue(bundle, ""); got != "current-aac" {
		t.Fatalf("expected populated AAC, got %q", got)
	}
}

func TestInstagramCAABloksRequestUsesCurrentNativeContract(t *testing.T) {
	loginCookies := &cookies.Cookies{Platform: types.Instagram}
	loginCookies.UpdateValues(nil)
	client := NewClient(ClientParams{
		Cookies: loginCookies,
		Log:     zerolog.Nop(),
	})
	client.mobileLogin = &mobileLoginState{
		PhoneID:         "family-device-id",
		DeviceID:        "qe-device-id",
		AndroidDeviceID: "android-0123456789abcdef",
		MachineID:       "machine-id",
		USDIDHeader:     "test-usdid-header",
	}
	client.caaLogin = &instagramCAALoginState{
		AAC:              "server-aac",
		WaterfallID:      "server-waterfall",
		AttestationNonce: "server-attestation-nonce",
		Mobile:           client.mobileLogin,
	}

	requestSeen := false
	client.http.HTTP.Transport = roundTripFunc(func(request *http.Request) (*http.Response, error) {
		requestSeen = true
		if request.Method != http.MethodPost {
			t.Fatalf("expected Bloks POST, got %s", request.Method)
		}
		expectedPath := "/api/v1/bloks/async_action/" + instagramCAASendEntrypoint + "/"
		if request.URL.Host != "i.instagram.com" || request.URL.Path != expectedPath {
			t.Fatalf("unexpected CAA endpoint %q", request.URL.String())
		}
		if request.Header.Get("X-Bloks-Version-Id") != bloks.BloksVersionInstagramAndroid ||
			request.Header.Get("X-Ig-App-Id") != useragent.IGAndroidAppID ||
			request.Header.Get("User-Agent") != useragent.IGAndroidUserAgent ||
			request.Header.Get("X-Meta-Usdid") != "test-usdid-header" ||
			request.Header.Get("X-Fb-Friendly-Name") != "IgApi: bloks/async_action/"+instagramCAASendEntrypoint+"/" {
			t.Fatal("Instagram CAA headers do not match the current signed APK profile")
		}
		var attestParams struct {
			Attestation []struct {
				Version        int    `json:"version"`
				Type           string `json:"type"`
				Errors         []int  `json:"errors"`
				ChallengeNonce string `json:"challenge_nonce"`
			} `json:"attestation"`
		}
		if err := json.Unmarshal([]byte(request.Header.Get("X-Ig-Attest-Params")), &attestParams); err != nil ||
			len(attestParams.Attestation) != 1 ||
			attestParams.Attestation[0].Version != 2 ||
			attestParams.Attestation[0].Type != "keystore" ||
			!reflect.DeepEqual(attestParams.Attestation[0].Errors, []int{-1013}) ||
			attestParams.Attestation[0].ChallengeNonce != "server-attestation-nonce" {
			t.Fatalf("unexpected Instagram attestation parameters: %+v (%v)", attestParams, err)
		}
		body, err := io.ReadAll(request.Body)
		if err != nil {
			t.Fatalf("failed to read CAA request: %v", err)
		}
		form, err := url.ParseQuery(string(body))
		if err != nil {
			t.Fatalf("failed to parse CAA request: %v", err)
		}
		if form.Get("_uuid") != "qe-device-id" ||
			form.Get("bloks_versioning_id") != bloks.BloksVersionInstagramAndroid {
			t.Fatalf("CAA request did not retain the login-scoped device/version: %v", form)
		}
		var clientContext map[string]string
		if err = json.Unmarshal([]byte(form.Get("bk_client_context")), &clientContext); err != nil {
			t.Fatalf("invalid CAA client context: %v", err)
		}
		if clientContext["bloks_version"] != bloks.BloksVersionInstagramAndroid ||
			clientContext["styles_id"] != "instagram" {
			t.Fatalf("unexpected CAA client context: %+v", clientContext)
		}
		var params map[string]any
		if err = json.Unmarshal([]byte(form.Get("params")), &params); err != nil {
			t.Fatalf("invalid CAA params: %v", err)
		}
		clientParams, clientOK := params["client_input_params"].(map[string]any)
		serverParams, serverOK := params["server_params"].(map[string]any)
		if !clientOK || !serverOK || clientParams["aac"] != "server-aac" ||
			clientParams["password"] != "#PWD_INSTAGRAM:4:test-envelope" ||
			clientParams["contact_point"] != "test-user" ||
			clientParams["password_contains_non_ascii"] != "true" ||
			clientParams["login_attempt_count"] != float64(3) || clientParams["try_num"] != float64(2) ||
			clientParams["device_id"] != "android-0123456789abcdef" ||
			clientParams["family_device_id"] != "family-device-id" || clientParams["machine_id"] != "machine-id" ||
			serverParams["waterfall_id"] != "server-waterfall" || serverParams["qe_device_id"] != "qe-device-id" ||
			serverParams["credential_type"] != "password" || serverParams["caller"] != "gslr" {
			t.Fatalf("unexpected CAA params: %+v", params)
		}
		passwordInputID, passwordInputOK := serverParams["password_text_input_id"].(string)
		usernameInputID, usernameInputOK := serverParams["username_text_input_id"].(string)
		if !passwordInputOK || !usernameInputOK || !strings.HasSuffix(passwordInputID, "ig:82") ||
			!strings.HasSuffix(usernameInputID, "ig:81") ||
			strings.TrimSuffix(passwordInputID, ":82") != strings.TrimSuffix(usernameInputID, ":81") {
			t.Fatalf("unexpected CAA input IDs: password=%q username=%q", passwordInputID, usernameInputID)
		}
		for _, key := range []string{
			"blocked_uids", "sim_phones", "aymh_accounts", "si_device_param_network_info", "sso_accounts_auth_data",
			"flash_call_permission_status", "accounts_list", "gms_incoming_call_retriever_eligibility", "lois_settings", "openid_tokens",
		} {
			if _, present := clientParams[key]; !present {
				t.Fatalf("current CAA client params are missing %q", key)
			}
		}
		for _, key := range []string{
			"two_step_login_type", "login_entry_point", "offline_experiment_group", "ar_event_source",
			"login_surface", "reg_flow_source", "access_flow_version",
		} {
			if _, present := serverParams[key]; !present {
				t.Fatalf("current CAA server params are missing %q", key)
			}
		}
		return mobileLoginTestResponse(request, http.StatusOK, nil, `{}`), nil
	})

	params, err := instagramCAACredentialParams(client.caaLogin, client.mobileLogin,
		bloks.BloksParamsInner{
			"client_input_params": map[string]any{
				"password":                    "#PWD_INSTAGRAM:4:test-envelope",
				"contact_point":               "test-user",
				"password_contains_non_ascii": true,
				"login_attempt_count":         3,
				"try_num":                     2,
			},
			"server_params": map[string]any{},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = client.makeInstagramBloksRequest(context.Background(), &bloks.BloksActionDocInstagram, instagramCAASendEntrypoint, params, "", "")
	if !requestSeen {
		t.Fatal("Instagram CAA request was not sent")
	}
}

func TestApplyInstagramCAALoginConvertsAuthorizationToCookies(t *testing.T) {
	authorization := base64.StdEncoding.EncodeToString(
		[]byte(`{"sessionid":"456%3Acaa-session","ds_user_id":"456","shbid":"caa-shbid"}`),
	)
	headers, err := json.Marshal(map[string]any{
		"IG-Set-Authorization": "Bearer IGT:2:" + authorization,
		"IG-Set-Ig-U-Rur":      `"NAO\054456\054caa-rur"`,
		"IG-Set-X-Mid":         "caa-mid",
		"X-Response-Code":      200,
		"X-Response-Flags":     []any{"native", true},
	})
	if err != nil {
		t.Fatalf("failed to marshal test headers: %v", err)
	}
	loginResponse := `{"status":"ok","logged_in_user":{"pk":"456","username":"caa-user"}}`
	loginData, err := json.Marshal(instagramCAALoginResponse{
		Headers:       string(headers),
		LoginResponse: loginResponse,
	})
	if err != nil {
		t.Fatalf("failed to marshal test login response: %v", err)
	}

	loginCookies := &cookies.Cookies{Platform: types.Instagram}
	loginCookies.UpdateValues(nil)
	client := NewClient(ClientParams{
		Cookies: loginCookies,
		Log:     zerolog.Nop(),
	})
	mobile := &mobileLoginState{
		PhoneID:         "family-device-id",
		DeviceID:        "qe-device-id",
		AndroidDeviceID: "android-0123456789abcdef",
		CSRFToken:       "caa-csrf",
	}
	state := &instagramCAALoginState{
		Browser: &bloks.Browser{LoginData: string(loginData)},
		Mobile:  mobile,
	}
	if err = client.applyInstagramCAALogin(context.Background(), state); err != nil {
		t.Fatalf("applyInstagramCAALogin returned error: %v", err)
	}
	if got := loginCookies.Get(cookies.IGCookieSessionID); got != "456%3Acaa-session" {
		t.Fatalf("unexpected CAA session cookie %q", got)
	}
	if got := loginCookies.Get(cookies.IGCookieDSUserID); got != "456" {
		t.Fatalf("unexpected CAA user ID cookie %q", got)
	}
	if got := loginCookies.Get(cookies.IGCookieMachineID); got != "caa-mid" {
		t.Fatalf("unexpected CAA machine ID cookie %q", got)
	}
	if got := loginCookies.Get(cookies.IGCookieRUR); got != `"NAO\054456\054caa-rur"` {
		t.Fatalf("unexpected CAA routing cookie %q", got)
	}
	if got := loginCookies.Get(cookies.IGCookieSHBID); got != "caa-shbid" {
		t.Fatalf("unexpected CAA shbid cookie %q", got)
	}
	if loginCookies.Get(cookies.IGCookieCSRFToken) == "" ||
		loginCookies.Get(cookies.IGCookieDeviceID) == "" {
		t.Fatal("CAA login did not create the required web-session cookies")
	}
}

func TestExactAccountRetainsOnlyAuthenticatedSession(t *testing.T) {
	for _, tc := range []struct {
		identifier, expected string
		ok                   bool
	}{
		{"@EXAMPLE", "", true}, {"example", "222", false}, {"name@example.test", "", false}, {"name@example.test", "111", true},
	} {
		jar := &cookies.Cookies{Platform: types.Instagram}
		jar.UpdateValues(nil)
		c := NewClient(ClientParams{Cookies: jar, Log: zerolog.Nop()})
		authorization := "Bearer IGT:2:" + base64.StdEncoding.EncodeToString([]byte(`{"sessionid":"111:fixture","ds_user_id":"111"}`))
		headers, _ := json.Marshal(map[string]string{"IG-Set-Authorization": authorization})
		login, _ := json.Marshal(instagramCAALoginResponse{Headers: string(headers), LoginResponse: `{"logged_in_user":{"pk":111,"username":"example"}}`})
		browser := &bloks.Browser{State: bloks.StateSuccess, LoginData: string(login), SubmittedPassword: "fixture"}
		c.mobileLogin = &mobileLoginState{DeviceID: "device", PhoneID: "phone", CSRFToken: "fixture"}
		c.caaLogin = &instagramCAALoginState{Mobile: c.mobileLogin, Browser: browser}
		step, err := c.DoInstagramCAALoginStepsExactAccount(t.Context(), nil, tc.identifier, tc.expected)
		if step != nil || (err == nil) != tc.ok || !tc.ok && err != ErrInstagramCAAUnsafeAccountStep {
			t.Fatalf("unexpected exact account result: %v", err)
		}
		if browser.SubmittedPassword != "" || c.caaLogin != nil || c.mobileLogin != nil || tc.ok && !c.HasNativeSession() {
			t.Fatal("sensitive login state retained or native session lost")
		}
	}
}

func TestParseInstagramCAAResponseHeadersRejectsStructuredValues(t *testing.T) {
	_, err := parseInstagramCAAResponseHeaders(`{"X-Invalid":{"nested":"value"}}`)
	if err == nil {
		t.Fatal("expected structured header value to be rejected")
	}
}

func TestInstagramAccountManagerDiscoveryAndSwitchUseCurrentNativeContract(t *testing.T) {
	currentAuthorization := "Bearer IGT:2:current-authorization"
	targetAuthorization := "Bearer IGT:2:" + base64.StdEncoding.EncodeToString(
		[]byte(`{"sessionid":"222%3Atarget-session","ds_user_id":"222"}`),
	)
	loginCookies := &cookies.Cookies{Platform: types.Instagram}
	loginCookies.UpdateValues(map[cookies.MetaCookieName]string{
		cookies.IGCookieCSRFToken: "test-csrf",
		cookies.IGCookieMachineID: "test-mid",
		cookies.IGCookieDeviceID:  "test-device-id",
		cookies.IGCookieSessionID: "111%3Acurrent-session",
		cookies.IGCookieDSUserID:  "111",
	})
	session := &instagramMobileSession{
		Authorization: currentAuthorization,
		UserID:        "111",
		Username:      "current_user",
		Device: types.InstagramLoginDevice{
			PhoneID:         "phone-id",
			DeviceID:        "device-id",
			AdvertisingID:   "advertising-id",
			AndroidDeviceID: "android-0123456789abcdef",
		},
	}
	client := NewClient(ClientParams{
		Cookies: loginCookies,
		Log:     zerolog.Nop(),
	})
	client.mobileSession.Store(session)
	mobile := &mobileLoginState{
		PhoneID:         session.Device.PhoneID,
		DeviceID:        session.Device.DeviceID,
		AdvertisingID:   session.Device.AdvertisingID,
		AndroidDeviceID: session.Device.AndroidDeviceID,
	}
	requestCount := 0
	client.http.HTTP.Transport = roundTripFunc(func(request *http.Request) (*http.Response, error) {
		requestCount++
		if request.Method != http.MethodPost ||
			request.Header.Get("Authorization") != currentAuthorization {
			t.Fatalf("unexpected Account Manager request: %s %v", request.Method, request.Header)
		}
		body, err := io.ReadAll(request.Body)
		if err != nil {
			t.Fatalf("failed to read Account Manager request: %v", err)
		}
		form, err := url.ParseQuery(string(body))
		if err != nil {
			t.Fatalf("failed to parse Account Manager request: %v", err)
		}
		switch request.URL.Path {
		case "/api/v1/fxcal/get_sso_accounts/":
			var tokens []instagramAccountManagerToken
			if err = json.Unmarshal([]byte(form.Get("tokens")), &tokens); err != nil {
				t.Fatalf("invalid Account Manager discovery token: %v", err)
			}
			expectedToken := newInstagramAccountManagerToken(session)
			if len(tokens) != 1 || tokens[0] != expectedToken ||
				form.Get("surface") != "account_switcher" ||
				form.Get("include_social_context") != "false" {
				t.Fatalf("unexpected Account Manager discovery form: %v", form)
			}
			return mobileLoginTestResponse(request, http.StatusOK, http.Header{
				"Set-Cookie": {"mid=rotated-mid; Path=/; Secure"},
			}, `{
				"result": [
					{
						"token": {"account_type": "Instagram"},
						"connected_accounts": [
							{
								"is_sso_enabled": true,
								"user_fbid": "222",
								"user": {"pk": 222, "pk_id": "222", "id": "222", "username": "linked_user"}
							},
							{
								"is_sso_enabled": true,
								"user_fbid": "111",
								"user": {"pk": 111, "pk_id": "111", "id": "111", "username": "current_user"}
							}
						]
					},
					{
						"token": {"account_type": "Threads"},
						"connected_accounts": [
							{
								"is_sso_enabled": true,
								"user_fbid": "333",
								"user": {"pk": 333, "pk_id": "333", "id": "333", "username": "current_user"}
							}
						]
					}
				]
			}`), nil
		case "/api/v1/fxcal/sso_login/":
			var token instagramAccountManagerToken
			if err = json.Unmarshal([]byte(form.Get("token")), &token); err != nil {
				t.Fatalf("invalid Account Manager login token: %v", err)
			}
			if token != newInstagramAccountManagerToken(session) ||
				form.Get("pk") != "222" ||
				form.Get("adid") != mobile.AdvertisingID ||
				form.Get("device_id") != mobile.AndroidDeviceID ||
				form.Get("guid") != mobile.DeviceID ||
				form.Get("phone_id") != mobile.PhoneID ||
				form.Get("surface") != "account_switcher" {
				t.Fatalf("unexpected Account Manager login form: %v", form)
			}
			return mobileLoginTestResponse(request, http.StatusOK, http.Header{
				"Ig-Set-Authorization": {targetAuthorization},
			}, `{"status":"ok","logged_in_user":{"pk":"222","username":"linked_user"}}`), nil
		default:
			t.Fatalf("unexpected Account Manager path %q", request.URL.Path)
			return nil, nil
		}
	})

	accounts, err := client.getInstagramAccountManagerAccounts(context.Background())
	if err != nil {
		t.Fatalf("failed to discover Account Manager profiles: %v", err)
	}
	expectedAccounts := []instagramAccountManagerAccount{
		{UserID: "111", Username: "current_user"},
		{UserID: "222", Username: "linked_user"},
	}
	if !reflect.DeepEqual(accounts, expectedAccounts) {
		t.Fatalf("unexpected Account Manager profiles: %#v", accounts)
	}
	if got := loginCookies.Get(cookies.IGCookieMachineID); got != "rotated-mid" {
		t.Fatalf("Account Manager discovery did not retain rotated machine ID: %q", got)
	}
	step := instagramAccountManagerSelectionStep(accounts)
	if step.StepID != "fi.mau.meta.instagram.account_manager" ||
		step.UserInputParams == nil ||
		len(step.UserInputParams.Fields) != 1 ||
		!reflect.DeepEqual(step.UserInputParams.Fields[0].Options, bridgev2.UnlocalizedOptions("current_user", "linked_user")) {
		t.Fatalf("unexpected Account Manager selection step: %#v", step)
	}
	if err = client.switchInstagramAccountManagerMobileAccount(
		context.Background(),
		mobile,
		accounts[1],
	); err != nil {
		t.Fatalf("failed to switch Account Manager profile: %v", err)
	}
	switchedSession := client.mobileSession.Load()
	if switchedSession == nil ||
		switchedSession.UserID != "222" ||
		switchedSession.Username != "linked_user" ||
		switchedSession.Authorization != targetAuthorization ||
		loginCookies.Get(cookies.IGCookieSessionID) != "222%3Atarget-session" ||
		loginCookies.Get(cookies.IGCookieDSUserID) != "222" ||
		requestCount != 2 {
		t.Fatalf(
			"Account Manager switch did not persist the target session: session=%#v requests=%d",
			switchedSession,
			requestCount,
		)
	}
}

func TestInstagramAccountManagerWebSwitchUsesCurrentContract(t *testing.T) {
	loginCookies := &cookies.Cookies{Platform: types.Instagram}
	loginCookies.UpdateValues(map[cookies.MetaCookieName]string{
		cookies.IGCookieCSRFToken: "test-csrf",
		cookies.IGCookieMachineID: "test-mid",
		cookies.IGCookieDeviceID:  "test-device-id",
		cookies.IGCookieSessionID: "111%3Aprimary-session",
		cookies.IGCookieDSUserID:  "111",
	})
	client := NewClient(ClientParams{
		Cookies: loginCookies,
		Log:     zerolog.Nop(),
	})
	client.configs.BrowserConfigTable.DTSGInitData.Token = "test-dtsg"
	client.configs.Jazoest = "test-jazoest"

	requestSeen := false
	client.http.HTTP.Transport = roundTripFunc(func(request *http.Request) (*http.Response, error) {
		requestSeen = true
		if request.Method != http.MethodPost ||
			request.URL.Path != "/api/v1/web/fxcal/ig_sso_login/" {
			t.Fatalf("unexpected Account Manager web request: %s %s", request.Method, request.URL.Path)
		}
		if request.Header.Get("X-Requested-With") != "XMLHttpRequest" ||
			request.Header.Get("Origin") != client.GetEndpoint("base_url") ||
			request.Header.Get("Referer") != client.GetEndpoint("messages") {
			t.Fatalf("unexpected Account Manager web headers: %v", request.Header)
		}
		body, err := io.ReadAll(request.Body)
		if err != nil {
			t.Fatalf("failed to read Account Manager web request: %v", err)
		}
		form, err := url.ParseQuery(string(body))
		if err != nil {
			t.Fatalf("failed to parse Account Manager web request: %v", err)
		}
		if form.Get("igUsername") != "linked_user" ||
			form.Get("fb_dtsg") != "test-dtsg" ||
			form.Get("jazoest") != "test-jazoest" {
			t.Fatalf("unexpected Account Manager web form: %v", form)
		}
		return mobileLoginTestResponse(request, http.StatusOK, http.Header{
			"Set-Cookie": {
				"sessionid=222%3Atarget-session; Path=/; Secure; HttpOnly",
				"ds_user_id=222; Path=/; Secure",
			},
		}, `{"status":"ok","authenticated":true,"failure_message":null}`), nil
	})

	if err := client.switchInstagramAccountManagerWebAccount(
		context.Background(),
		"linked_user",
	); err != nil {
		t.Fatalf("failed to switch Account Manager web profile: %v", err)
	}
	if !requestSeen ||
		loginCookies.Get(cookies.IGCookieSessionID) != "222%3Atarget-session" ||
		loginCookies.Get(cookies.IGCookieDSUserID) != "222" {
		t.Fatal("Account Manager web switch did not retain the selected web session")
	}

	client.http.HTTP.Transport = roundTripFunc(func(request *http.Request) (*http.Response, error) {
		return mobileLoginTestResponse(
			request,
			http.StatusOK,
			nil,
			`{"status":"ok","authenticated":false,"failure_message":null}`,
		), nil
	})
	if err := client.switchInstagramAccountManagerWebAccount(
		context.Background(),
		"linked_user",
	); err == nil {
		t.Fatal("expected an unauthenticated Account Manager web response to be rejected")
	}
}
