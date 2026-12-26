package webapi

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/go-pkgz/rest"
	"github.com/go-pkgz/routegroup"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/umputun/tg-spam/app/config"
	"github.com/umputun/tg-spam/app/events"
	"github.com/umputun/tg-spam/app/storage"
	"github.com/umputun/tg-spam/app/storage/engine"
	"github.com/umputun/tg-spam/app/webapi/mocks"
	"github.com/umputun/tg-spam/lib/approved"
	"github.com/umputun/tg-spam/lib/spamcheck"
)

func TestServer_Run(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srv := NewServer(Config{ListenAddr: ":9876", Version: "dev", Detector: &mocks.DetectorMock{},
		SpamFilter: &mocks.SpamFilterMock{}})
	done := make(chan struct{})
	go func() {
		err := srv.Run(ctx)
		assert.NoError(t, err)
		close(done)
	}()
	require.Eventually(t, func() bool {
		resp, err := http.Get("http://localhost:9876/ping")
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	}, 2*time.Second, 50*time.Millisecond, "server did not start")
	resp, err := http.Get("http://localhost:9876/ping")
	require.NoError(t, err)
	t.Log(resp)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Equal(t, "pong", string(body))
	assert.Contains(t, resp.Header.Get("App-Name"), "tg-spam")
	assert.Contains(t, resp.Header.Get("App-Version"), "dev")
	cancel()
	<-done
}
func TestServer_RunAuth(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mockDetector := &mocks.DetectorMock{
		CheckFunc: func(req spamcheck.Request) (bool, []spamcheck.Response) {
			return false, []spamcheck.Response{{Details: "not spam"}}
		},
	}
	mockSpamFilter := &mocks.SpamFilterMock{}
	hashedPassword, err := rest.GenerateBcryptHash("test")
	require.NoError(t, err)
	t.Logf("hashed password: %s", hashedPassword)
	noAuthDone := make(chan struct{})
	authDone := make(chan struct{})
	t.Run("NoAuth", func(t *testing.T) {
		srv := NewServer(Config{
			ListenAddr: ":9877",
			Version:    "dev",
			Detector:   mockDetector,
			SpamFilter: mockSpamFilter,
			// no auth hash provided - auth disabled
		})
		go func() {
			err := srv.Run(ctx)
			assert.NoError(t, err)
			close(noAuthDone)
		}()
		require.Eventually(t, func() bool {
			resp, err := http.Get("http://localhost:9877/ping")
			if err != nil {
				return false
			}
			defer resp.Body.Close()
			return resp.StatusCode == http.StatusOK
		}, time.Second*2, time.Millisecond*50, "server did not start")
		t.Run("ping", func(t *testing.T) {
			resp, err := http.Get("http://localhost:9877/ping")
			require.NoError(t, err)
			defer resp.Body.Close()
			assert.Equal(t, http.StatusOK, resp.StatusCode)
		})
		t.Run("no auth required", func(t *testing.T) {
			resp, err := http.Get("http://localhost:9877/check")
			require.NoError(t, err)
			defer resp.Body.Close()
			// no authentication required, but this path doesn't exist, so expect 404
			assert.Equal(t, http.StatusNotFound, resp.StatusCode)
		})
	})
	t.Run("BasicAuth", func(t *testing.T) {
		srv := NewServer(Config{
			ListenAddr: ":9878",
			Version:    "dev",
			Detector:   mockDetector,
			SpamFilter: mockSpamFilter,
			AuthHash:   hashedPassword,
		})
		go func() {
			err := srv.Run(ctx)
			assert.NoError(t, err)
			close(authDone)
		}()
		require.Eventually(t, func() bool {
			resp, err := http.Get("http://localhost:9878/ping")
			if err != nil {
				return false
			}
			defer resp.Body.Close()
			return resp.StatusCode == http.StatusOK
		}, time.Second*2, time.Millisecond*50, "server did not start")
		t.Run("ping", func(t *testing.T) {
			resp, err := http.Get("http://localhost:9878/ping")
			require.NoError(t, err)
			defer resp.Body.Close()
			assert.Equal(t, http.StatusOK, resp.StatusCode)
		})
		t.Run("unauthorized_no_auth", func(t *testing.T) {
			resp, err := http.Get("http://localhost:9878/check")
			require.NoError(t, err)
			defer resp.Body.Close()
			assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
			assert.Equal(t, `Basic realm="restricted", charset="UTF-8"`, resp.Header.Get("WWW-Authenticate"))
		})
		t.Run("unauthorized_wrong_password", func(t *testing.T) {
			reqBody, err := json.Marshal(map[string]string{
				"msg":     "spam example",
				"user_id": "user123",
			})
			require.NoError(t, err)
			req, err := http.NewRequest("POST", "http://localhost:9878/check", bytes.NewBuffer(reqBody))
			require.NoError(t, err)
			req.SetBasicAuth("tg-spam", "bad")
			resp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			defer resp.Body.Close()
			assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
			assert.Equal(t, `Basic realm="restricted", charset="UTF-8"`, resp.Header.Get("WWW-Authenticate"))
		})
		t.Run("authorized_correct_password", func(t *testing.T) {
			reqBody, err := json.Marshal(map[string]string{
				"msg":     "spam example",
				"user_id": "user123",
			})
			require.NoError(t, err)
			req, err := http.NewRequest("POST", "http://localhost:9878/check", bytes.NewBuffer(reqBody))
			require.NoError(t, err)
			req.SetBasicAuth("tg-spam", "test")
			resp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			defer resp.Body.Close()
			assert.Equal(t, http.StatusOK, resp.StatusCode)
		})
	})
	cancel()
	<-noAuthDone
	<-authDone
}

func TestServer_checkBasicAuth(t *testing.T) {
	startupHash, err := rest.GenerateBcryptHash("startup")
	require.NoError(t, err)
	rotatedHash, err := rest.GenerateBcryptHash("rotated")
	require.NoError(t, err)

	t.Run("wrong user rejected", func(t *testing.T) {
		srv := &Server{AuthHash: startupHash, AppSettings: &config.Settings{}}
		assert.False(t, srv.checkBasicAuth("other", "startup"))
	})

	t.Run("startup hash wins when AppSettings empty", func(t *testing.T) {
		srv := &Server{AuthHash: startupHash, AppSettings: &config.Settings{}}
		assert.True(t, srv.checkBasicAuth("tg-spam", "startup"))
		assert.False(t, srv.checkBasicAuth("tg-spam", "rotated"))
	})

	t.Run("AppSettings hash wins when set - simulates DB rotation via reload", func(t *testing.T) {
		srv := &Server{
			AuthHash:    startupHash,
			AppSettings: &config.Settings{Server: config.ServerSettings{AuthHash: rotatedHash}}}
		assert.True(t, srv.checkBasicAuth("tg-spam", "rotated"), "new DB hash must be active")
		assert.False(t, srv.checkBasicAuth("tg-spam", "startup"), "old startup hash must no longer work")
	})

	t.Run("nil AppSettings falls back to startup hash", func(t *testing.T) {
		srv := &Server{AuthHash: startupHash}
		assert.True(t, srv.checkBasicAuth("tg-spam", "startup"))
	})

	t.Run("both empty rejects all", func(t *testing.T) {
		srv := &Server{AppSettings: &config.Settings{}}
		assert.False(t, srv.checkBasicAuth("tg-spam", ""))
		assert.False(t, srv.checkBasicAuth("tg-spam", "anything"))
	})

	t.Run("AppSettings AuthUser overrides default", func(t *testing.T) {
		srv := &Server{
			AuthHash:    startupHash,
			AppSettings: &config.Settings{Server: config.ServerSettings{AuthUser: "custom"}}}
		assert.True(t, srv.checkBasicAuth("custom", "startup"))
		assert.False(t, srv.checkBasicAuth("tg-spam", "startup"), "default must not work when AuthUser is set")
	})

	t.Run("startup AuthUser used when AppSettings empty", func(t *testing.T) {
		srv := &Server{AuthUser: "startupuser", AuthHash: startupHash, AppSettings: &config.Settings{}}
		assert.True(t, srv.checkBasicAuth("startupuser", "startup"))
		assert.False(t, srv.checkBasicAuth("tg-spam", "startup"))
	})

	t.Run("AppSettings AuthUser wins over startup", func(t *testing.T) {
		srv := &Server{
			AuthUser:    "startupuser",
			AuthHash:    startupHash,
			AppSettings: &config.Settings{Server: config.ServerSettings{AuthUser: "settingsuser"}}}
		assert.True(t, srv.checkBasicAuth("settingsuser", "startup"))
		assert.False(t, srv.checkBasicAuth("startupuser", "startup"))
	})
}

func TestServer_routes(t *testing.T) {
	detectorMock := &mocks.DetectorMock{
		CheckFunc: func(req spamcheck.Request) (bool, []spamcheck.Response) {
			return false, []spamcheck.Response{{Details: "not spam"}}
		},
		ApprovedUsersFunc: func() []approved.UserInfo {
			return []approved.UserInfo{
				{UserID: "user1", UserName: "name1"},
				{UserID: "user2", UserName: "name2"}}
		},
		AddApprovedUserFunc: func(user approved.UserInfo) error {
			return nil
		},
		RemoveApprovedUserFunc: func(id string) error {
			return nil
		},
		GetLuaPluginNamesFunc: func() []string {
			return []string{"plugin1", "plugin2", "plugin3"}
		},
	}
	detectedSpamMock := &mocks.DetectedSpamMock{
		FindByUserIDFunc: func(ctx context.Context, userID int64) (*storage.DetectedSpamInfo, error) {
			if userID == 123 {
				return &storage.DetectedSpamInfo{
					ID:        123,
					GID:       "gid123",
					Text:      "spam example",
					UserID:    123,
					UserName:  "user",
					Checks:    []spamcheck.Response{{Spam: true, Name: "test", Details: "this was spam"}},
					Timestamp: time.Date(2025, 1, 25, 10, 0, 0, 0, time.UTC),
				}, nil
			}
			return nil, nil // not found
		},
	}
	spamFilterMock := &mocks.SpamFilterMock{
		UpdateHamFunc:               func(msg string) error { return nil },
		UpdateSpamFunc:              func(msg string) error { return nil },
		RemoveDynamicSpamSampleFunc: func(sample string) error { return nil },
		RemoveDynamicHamSampleFunc:  func(sample string) error { return nil },
	}
	locatorMock := &mocks.LocatorMock{
		UserIDByNameFunc: func(ctx context.Context, userName string) int64 {
			if userName == "user1" {
				return 12345
			}
			return 0
		},
	}
	server := NewServer(Config{
		Detector:     detectorMock,
		SpamFilter:   spamFilterMock,
		Locator:      locatorMock,
		DetectedSpam: detectedSpamMock,
	})
	ts := httptest.NewServer(server.routes(routegroup.New(http.NewServeMux())))
	defer ts.Close()
	t.Run("check", func(t *testing.T) {
		detectorMock.ResetCalls()
		reqBody, err := json.Marshal(map[string]string{
			"msg":     "spam example",
			"user_id": "user123",
		})
		require.NoError(t, err)
		resp, err := http.Post(ts.URL+"/check", "application/json", bytes.NewBuffer(reqBody))
		require.NoError(t, err)
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Equal(t, "application/json; charset=utf-8", resp.Header.Get("Content-Type"))
		assert.Len(t, detectorMock.CheckCalls(), 1)
		assert.Equal(t, "spam example", detectorMock.CheckCalls()[0].Req.Msg)
		assert.Equal(t, "user123", detectorMock.CheckCalls()[0].Req.UserID)
	})
	t.Run("check by id found", func(t *testing.T) {
		detectedSpamMock.ResetCalls()
		resp, err := http.Get(ts.URL + "/check/123")
		require.NoError(t, err)
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		defer resp.Body.Close()
		assert.Equal(t, "application/json; charset=utf-8", resp.Header.Get("Content-Type"))
		assert.Len(t, detectedSpamMock.FindByUserIDCalls(), 1)
		assert.Equal(t, int64(123), detectedSpamMock.FindByUserIDCalls()[0].UserID)
		assert.JSONEq(t, `{"status":"spam","info":{"user_name":"user","message":"spam example","timestamp":"2025-01-25T10:00:00Z","checks":[{"name":"test","spam":true,"details":"this was spam"}]}}`+"\n", string(body))
	})
	t.Run("check by id not found", func(t *testing.T) {
		detectedSpamMock.ResetCalls()
		resp, err := http.Get(ts.URL + "/check/456")
		require.NoError(t, err)
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		defer resp.Body.Close()
		assert.Equal(t, "application/json; charset=utf-8", resp.Header.Get("Content-Type"))
		assert.Len(t, detectedSpamMock.FindByUserIDCalls(), 1)
		assert.Equal(t, int64(456), detectedSpamMock.FindByUserIDCalls()[0].UserID)
		assert.JSONEq(t, `{"status":"ham"}`+"\n", string(body))
	})
	t.Run("update spam", func(t *testing.T) {
		detectorMock.ResetCalls()
		reqBody, err := json.Marshal(map[string]string{
			"msg": "test message",
		})
		require.NoError(t, err)
		resp, err := http.Post(ts.URL+"/update/spam", "application/json", bytes.NewBuffer(reqBody))
		require.NoError(t, err)
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Equal(t, "application/json; charset=utf-8", resp.Header.Get("Content-Type"))
		assert.Len(t, spamFilterMock.UpdateSpamCalls(), 1)
		assert.Equal(t, "test message", spamFilterMock.UpdateSpamCalls()[0].Msg)
	})
	t.Run("update ham", func(t *testing.T) {
		detectorMock.ResetCalls()
		reqBody, err := json.Marshal(map[string]string{
			"msg": "test message",
		})
		require.NoError(t, err)
		resp, err := http.Post(ts.URL+"/update/ham", "application/json", bytes.NewBuffer(reqBody))
		require.NoError(t, err)
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Equal(t, "application/json; charset=utf-8", resp.Header.Get("Content-Type"))
		assert.Len(t, spamFilterMock.UpdateHamCalls(), 1)
		assert.Equal(t, "test message", spamFilterMock.UpdateHamCalls()[0].Msg)
	})
	t.Run("delete ham sample", func(t *testing.T) {
		detectorMock.ResetCalls()
		reqBody, err := json.Marshal(map[string]string{
			"msg": "test message",
		})
		require.NoError(t, err)
		req, err := http.NewRequest("POST", ts.URL+"/delete/ham", bytes.NewBuffer(reqBody))
		require.NoError(t, err)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Equal(t, "application/json; charset=utf-8", resp.Header.Get("Content-Type"))
		assert.Len(t, spamFilterMock.RemoveDynamicHamSampleCalls(), 1)
		assert.Equal(t, "test message", spamFilterMock.RemoveDynamicHamSampleCalls()[0].Sample)
	})
	t.Run("delete spam sample", func(t *testing.T) {
		detectorMock.ResetCalls()
		reqBody, err := json.Marshal(map[string]string{
			"msg": "test message",
		})
		require.NoError(t, err)
		req, err := http.NewRequest("POST", ts.URL+"/delete/spam", bytes.NewBuffer(reqBody))
		require.NoError(t, err)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Equal(t, "application/json; charset=utf-8", resp.Header.Get("Content-Type"))
		assert.Len(t, spamFilterMock.RemoveDynamicSpamSampleCalls(), 1)
		assert.Equal(t, "test message", spamFilterMock.RemoveDynamicSpamSampleCalls()[0].Sample)
	})
	t.Run("add user", func(t *testing.T) {
		detectorMock.ResetCalls()
		locatorMock.ResetCalls()
		req, err := http.NewRequest("POST", ts.URL+"/users/add", bytes.NewBuffer([]byte(`{"user_id" : "123", "user_name":"user1"}`)))
		require.NoError(t, err)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Equal(t, "application/json; charset=utf-8", resp.Header.Get("Content-Type"))
		assert.Len(t, detectorMock.AddApprovedUserCalls(), 1)
		assert.Equal(t, "123", detectorMock.AddApprovedUserCalls()[0].User.UserID)
	})
	t.Run("add user without id", func(t *testing.T) {
		detectorMock.ResetCalls()
		locatorMock.ResetCalls()
		req, err := http.NewRequest("POST", ts.URL+"/users/add", bytes.NewBuffer([]byte(`{"user_name" : "user1"}`)))
		require.NoError(t, err)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Equal(t, "application/json; charset=utf-8", resp.Header.Get("Content-Type"))
		assert.Len(t, detectorMock.AddApprovedUserCalls(), 1)
		assert.Equal(t, "12345", detectorMock.AddApprovedUserCalls()[0].User.UserID)
		assert.Len(t, locatorMock.UserIDByNameCalls(), 1)
		assert.Equal(t, "user1", locatorMock.UserIDByNameCalls()[0].UserName)
	})
	t.Run("add user by name, not found", func(t *testing.T) {
		detectorMock.ResetCalls()
		locatorMock.ResetCalls()
		req, err := http.NewRequest("POST", ts.URL+"/users/add", bytes.NewBuffer([]byte(`{"user_name" : "user2"}`)))
		require.NoError(t, err)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
		assert.Len(t, locatorMock.UserIDByNameCalls(), 1)
		assert.Equal(t, "user2", locatorMock.UserIDByNameCalls()[0].UserName)
	})
	t.Run("remove user by id", func(t *testing.T) {
		detectorMock.ResetCalls()
		locatorMock.ResetCalls()
		req, err := http.NewRequest("POST", ts.URL+"/users/delete", bytes.NewBuffer([]byte(`{"user_id" : "123"}`)))
		require.NoError(t, err)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Equal(t, "application/json; charset=utf-8", resp.Header.Get("Content-Type"))
		assert.Len(t, detectorMock.RemoveApprovedUserCalls(), 1)
		assert.Equal(t, "123", detectorMock.RemoveApprovedUserCalls()[0].ID)
		assert.Empty(t, locatorMock.UserIDByNameCalls())
	})
	t.Run("remove user by name", func(t *testing.T) {
		detectorMock.ResetCalls()
		locatorMock.ResetCalls()
		req, err := http.NewRequest("POST", ts.URL+"/users/delete", bytes.NewBuffer([]byte(`{"user_name" : "user1"}`)))
		require.NoError(t, err)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Equal(t, "application/json; charset=utf-8", resp.Header.Get("Content-Type"))
		assert.Len(t, detectorMock.RemoveApprovedUserCalls(), 1)
		assert.Equal(t, "12345", detectorMock.RemoveApprovedUserCalls()[0].ID)
		assert.Len(t, locatorMock.UserIDByNameCalls(), 1)
		assert.Equal(t, "user1", locatorMock.UserIDByNameCalls()[0].UserName)
	})
	t.Run("get approved users", func(t *testing.T) {
		detectorMock.ResetCalls()
		resp, err := http.Get(ts.URL + "/users")
		require.NoError(t, err)
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Equal(t, "application/json; charset=utf-8", resp.Header.Get("Content-Type"))
		assert.Len(t, detectorMock.ApprovedUsersCalls(), 1)
		respBody, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		assert.JSONEq(t, `{"user_ids":[{"user_id":"user1","user_name":"name1","timestamp":"0001-01-01T00:00:00Z"},{"user_id":"user2","user_name":"name2","timestamp":"0001-01-01T00:00:00Z"}]}`+"\n", string(respBody))
	})
	t.Run("get settings", func(t *testing.T) {
		// initialize AppSettings with the domain model
		server.AppSettings = &config.Settings{
			MinMsgLen: 10,
		}
		resp, err := http.Get(ts.URL + "/settings")
		require.NoError(t, err)
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Equal(t, "application/json; charset=utf-8", resp.Header.Get("Content-Type"))
		// decode response into config.Settings model
		var res config.Settings
		err = json.NewDecoder(resp.Body).Decode(&res)
		require.NoError(t, err)
		assert.Equal(t, 10, res.MinMsgLen)
	})
}
func TestServer_checkHandler(t *testing.T) {
	mockDetector := &mocks.DetectorMock{
		CheckFunc: func(req spamcheck.Request) (bool, []spamcheck.Response) {
			if req.UserID == "" {
				// for empty user ID, include a CAS check with "check disabled"
				return false, []spamcheck.Response{
					{Details: "not spam"},
					{Name: "cas", Spam: false, Details: "check disabled"},
				}
			}
			if req.Msg == "spam example" {
				return true, []spamcheck.Response{{Spam: true, Name: "test", Details: "this was spam"}}
			}
			return false, []spamcheck.Response{{Details: "not spam"}}
		},
	}
	server := NewServer(Config{
		Detector: mockDetector,
		Version:  "1.0",
	})
	t.Run("spam", func(t *testing.T) {
		reqBody, err := json.Marshal(map[string]string{
			"msg":     "spam example",
			"user_id": "user123",
		})
		require.NoError(t, err)
		req, err := http.NewRequest("POST", "/check", bytes.NewBuffer(reqBody))
		require.NoError(t, err)
		rr := httptest.NewRecorder()
		handler := http.HandlerFunc(server.checkMsgHandler)
		handler.ServeHTTP(rr, req)
		assert.Equal(t, http.StatusOK, rr.Code, "handler returned wrong status code")
		var response struct {
			Spam   bool                 `json:"spam"`
			Checks []spamcheck.Response `json:"checks"`
		}
		err = json.Unmarshal(rr.Body.Bytes(), &response)
		require.NoError(t, err, "error unmarshalling response")
		assert.True(t, response.Spam, "expected spam")
		assert.Equal(t, "test", response.Checks[0].Name, "unexpected check name")
		assert.Equal(t, "this was spam", response.Checks[0].Details, "unexpected check result")
	})
	t.Run("not spam", func(t *testing.T) {
		reqBody, err := json.Marshal(map[string]string{
			"msg":     "not spam example",
			"user_id": "user123",
		})
		require.NoError(t, err)
		req, err := http.NewRequest("POST", "/check", bytes.NewBuffer(reqBody))
		require.NoError(t, err)
		rr := httptest.NewRecorder()
		handler := http.HandlerFunc(server.checkMsgHandler)
		handler.ServeHTTP(rr, req)
		assert.Equal(t, http.StatusOK, rr.Code, "handler returned wrong status code")
		var response struct {
			Spam   bool                 `json:"spam"`
			Checks []spamcheck.Response `json:"checks"`
		}
		err = json.Unmarshal(rr.Body.Bytes(), &response)
		require.NoError(t, err, "error unmarshalling response")
		assert.False(t, response.Spam, "expected not spam")
		assert.Equal(t, "not spam", response.Checks[0].Details, "unexpected check result")
	})
	t.Run("empty user ID", func(t *testing.T) {
		reqBody, err := json.Marshal(map[string]string{
			"msg":     "test message",
			"user_id": "",
		})
		require.NoError(t, err)
		req, err := http.NewRequest("POST", "/check", bytes.NewBuffer(reqBody))
		require.NoError(t, err)
		rr := httptest.NewRecorder()
		handler := http.HandlerFunc(server.checkMsgHandler)
		handler.ServeHTTP(rr, req)
		assert.Equal(t, http.StatusOK, rr.Code, "handler returned wrong status code")
		var response struct {
			Spam   bool                 `json:"spam"`
			Checks []spamcheck.Response `json:"checks"`
		}
		err = json.Unmarshal(rr.Body.Bytes(), &response)
		require.NoError(t, err, "error unmarshalling response")
		// verify that the CAS check shows "check disabled"
		var casCheck *spamcheck.Response
		for _, check := range response.Checks {
			if check.Name == "cas" {
				casCheck = &check
				break
			}
		}
		require.NotNil(t, casCheck, "CAS check should be included in results")
		assert.False(t, casCheck.Spam)
		assert.Equal(t, "check disabled", casCheck.Details)
	})
	t.Run("bad request", func(t *testing.T) {
		reqBody := []byte("bad request")
		req, err := http.NewRequest("POST", "/check", bytes.NewBuffer(reqBody))
		require.NoError(t, err)
		req.Body.Close()
		rr := httptest.NewRecorder()
		handler := http.HandlerFunc(server.checkMsgHandler)
		handler.ServeHTTP(rr, req)
		assert.Equal(t, http.StatusBadRequest, rr.Code, "handler returned wrong status code")
	})
}
func TestServer_updateSampleHandler(t *testing.T) {
	spamFilterMock := &mocks.SpamFilterMock{
		UpdateSpamFunc: func(msg string) error {
			if msg == "error" {
				return assert.AnError
			}
			return nil
		},
		UpdateHamFunc: func(msg string) error {
			if msg == "error" {
				return assert.AnError
			}
			return nil
		},
	}
	server := NewServer(Config{SpamFilter: spamFilterMock})
	t.Run("successful update ham", func(t *testing.T) {
		spamFilterMock.ResetCalls()
		reqBody, err := json.Marshal(map[string]string{
			"msg": "test message",
		})
		require.NoError(t, err)
		req, err := http.NewRequest("POST", "/update", bytes.NewBuffer(reqBody))
		require.NoError(t, err)
		rr := httptest.NewRecorder()
		handler := http.HandlerFunc(server.updateSampleHandler(spamFilterMock.UpdateHam))
		handler.ServeHTTP(rr, req)
		assert.Equal(t, http.StatusOK, rr.Code, "handler returned wrong status code")
		var response struct {
			Updated bool   `json:"updated"`
			Msg     string `json:"msg"`
		}
		err = json.Unmarshal(rr.Body.Bytes(), &response)
		require.NoError(t, err)
		assert.True(t, response.Updated)
		assert.Equal(t, "test message", response.Msg)
		assert.Len(t, spamFilterMock.UpdateHamCalls(), 1)
		assert.Equal(t, "test message", spamFilterMock.UpdateHamCalls()[0].Msg)
	})
	t.Run("update ham with error", func(t *testing.T) {
		spamFilterMock.ResetCalls()
		reqBody, err := json.Marshal(map[string]string{
			"msg": "error",
		})
		require.NoError(t, err)
		req, err := http.NewRequest("POST", "/update", bytes.NewBuffer(reqBody))
		require.NoError(t, err)
		rr := httptest.NewRecorder()
		handler := http.HandlerFunc(server.updateSampleHandler(spamFilterMock.UpdateHam))
		handler.ServeHTTP(rr, req)
		assert.Equal(t, http.StatusInternalServerError, rr.Code, "handler returned wrong status code")
		var response struct {
			Err     string `json:"error"`
			Details string `json:"details"`
		}
		err = json.Unmarshal(rr.Body.Bytes(), &response)
		require.NoError(t, err)
		assert.Equal(t, "can't update samples", response.Err)
		assert.Equal(t, "assert.AnError general error for testing", response.Details)
		assert.Len(t, spamFilterMock.UpdateHamCalls(), 1)
		assert.Equal(t, "error", spamFilterMock.UpdateHamCalls()[0].Msg)
	})
	t.Run("bad request", func(t *testing.T) {
		spamFilterMock.ResetCalls()
		reqBody := []byte("bad request")
		req, err := http.NewRequest("POST", "/update", bytes.NewBuffer(reqBody))
		require.NoError(t, err)
		rr := httptest.NewRecorder()
		handler := http.HandlerFunc(server.updateSampleHandler(spamFilterMock.UpdateHam))
		handler.ServeHTTP(rr, req)
		assert.Equal(t, http.StatusBadRequest, rr.Code, "handler returned wrong status code")
	})
}
func TestServer_deleteSampleHandler(t *testing.T) {
	spamFilterMock := &mocks.SpamFilterMock{
		RemoveDynamicHamSampleFunc: func(sample string) error { return nil },
		DynamicSamplesFunc: func() ([]string, []string, error) {
			return []string{"spam1", "spam2"}, []string{"ham1", "ham2"}, nil
		},
	}
	server := NewServer(Config{SpamFilter: spamFilterMock})
	t.Run("successful delete ham sample", func(t *testing.T) {
		spamFilterMock.ResetCalls()
		reqBody, err := json.Marshal(map[string]string{
			"msg": "test message",
		})
		require.NoError(t, err)
		req, err := http.NewRequest("POST", "/delete/ham", bytes.NewBuffer(reqBody))
		require.NoError(t, err)
		rr := httptest.NewRecorder()
		handler := http.HandlerFunc(server.deleteSampleHandler(spamFilterMock.RemoveDynamicHamSample))
		handler.ServeHTTP(rr, req)
		assert.Equal(t, http.StatusOK, rr.Code, "handler returned wrong status code")
		var response struct {
			Deleted bool   `json:"deleted"`
			Msg     string `json:"msg"`
		}
		err = json.Unmarshal(rr.Body.Bytes(), &response)
		require.NoError(t, err)
		assert.True(t, response.Deleted)
		assert.Equal(t, "test message", response.Msg)
		require.Len(t, spamFilterMock.RemoveDynamicHamSampleCalls(), 1)
		assert.Equal(t, "test message", spamFilterMock.RemoveDynamicHamSampleCalls()[0].Sample)
	})
	t.Run("delete ham sample from htmx", func(t *testing.T) {
		spamFilterMock.ResetCalls()
		req, err := http.NewRequest("POST", "/delete/ham", http.NoBody)
		require.NoError(t, err)
		req.Header.Add("HX-Request", "true") // simulating HTMX request
		// set form htmx request, msg in r.FormValue("msg")
		req.Form = url.Values{}
		req.Form.Set("msg", "test message")
		rr := httptest.NewRecorder()
		handler := http.HandlerFunc(server.deleteSampleHandler(spamFilterMock.RemoveDynamicHamSample))
		handler.ServeHTTP(rr, req)
		assert.Equal(t, http.StatusOK, rr.Code, "handler returned wrong status code")
		body := rr.Body.String()
		t.Log(body)
		assert.Contains(t, body, "Spam Samples (2)", "response should contain spam samples")
		assert.Contains(t, body, "Ham Samples (2)", "response should contain ham samples")
		require.Len(t, spamFilterMock.RemoveDynamicHamSampleCalls(), 1)
		assert.Equal(t, "test message", spamFilterMock.RemoveDynamicHamSampleCalls()[0].Sample)
	})
	t.Run("delete ham sample with error", func(t *testing.T) {
		spamFilterMock.RemoveDynamicHamSampleFunc = func(sample string) error { return assert.AnError }
		spamFilterMock.ResetCalls()
		reqBody, err := json.Marshal(map[string]string{
			"msg": "test message",
		})
		require.NoError(t, err)
		req, err := http.NewRequest("POST", "/delete/ham", bytes.NewBuffer(reqBody))
		require.NoError(t, err)
		rr := httptest.NewRecorder()
		handler := http.HandlerFunc(server.deleteSampleHandler(spamFilterMock.RemoveDynamicHamSample))
		handler.ServeHTTP(rr, req)
		assert.Equal(t, http.StatusInternalServerError, rr.Code, "handler returned wrong status code")
	})
}
func TestServer_updateApprovedUsersHandler(t *testing.T) {
	mockDetector := &mocks.DetectorMock{
		AddApprovedUserFunc: func(user approved.UserInfo) error {
			if user.UserID == "error" {
				return assert.AnError
			}
			return nil
		},
		ApprovedUsersFunc: func() []approved.UserInfo {
			return []approved.UserInfo{{UserID: "12345", UserName: "user1"}, {UserID: "67890", UserName: "user2"}}
		},
	}
	locatorMock := &mocks.LocatorMock{
		UserIDByNameFunc: func(ctx context.Context, userName string) int64 {
			if userName == "user1" {
				return 12345
			}
			return 0
		},
	}
	server := NewServer(Config{Detector: mockDetector, Locator: locatorMock})
	t.Run("successful update by name", func(t *testing.T) {
		mockDetector.ResetCalls()
		locatorMock.ResetCalls()
		req, err := http.NewRequest("POST", "/users/add", bytes.NewBuffer([]byte(`{"user_name" : "user1"}`)))
		require.NoError(t, err)
		rr := httptest.NewRecorder()
		handler := http.HandlerFunc(server.updateApprovedUsersHandler(server.Detector.AddApprovedUser))
		handler.ServeHTTP(rr, req)
		assert.Equal(t, http.StatusOK, rr.Code, "handler returned wrong status code")
		var response struct {
			Updated  bool   `json:"updated"`
			UserID   string `json:"user_id"`
			UserName string `json:"user_name"`
		}
		err = json.Unmarshal(rr.Body.Bytes(), &response)
		require.NoError(t, err)
		assert.True(t, response.Updated)
		assert.Equal(t, "12345", response.UserID)
		assert.Equal(t, "user1", response.UserName)
		assert.Len(t, mockDetector.AddApprovedUserCalls(), 1)
		assert.Equal(t, "12345", mockDetector.AddApprovedUserCalls()[0].User.UserID)
		assert.Len(t, locatorMock.UserIDByNameCalls(), 1)
		assert.Equal(t, "user1", locatorMock.UserIDByNameCalls()[0].UserName)
	})
	t.Run("successful update from htmx", func(t *testing.T) {
		mockDetector.ResetCalls()
		locatorMock.ResetCalls()
		req, err := http.NewRequest("POST", "/users/add", http.NoBody)
		require.NoError(t, err)
		req.Header.Add("HX-Request", "true") // simulating HTMX request
		req.Form = url.Values{}
		req.Form.Set("user_id", "123")
		req.Form.Set("user_name", "user1")
		rr := httptest.NewRecorder()
		handler := http.HandlerFunc(server.updateApprovedUsersHandler(server.Detector.AddApprovedUser))
		handler.ServeHTTP(rr, req)
		assert.Equal(t, http.StatusOK, rr.Code, "handler returned wrong status code")
		body := rr.Body.String()
		t.Log(body)
		assert.Contains(t, body, "<h4>Approved Users (2)</h4>", "response should contain approved users header")
		assert.Contains(t, body, "user1")
		assert.Contains(t, body, "user2")
		assert.Len(t, mockDetector.AddApprovedUserCalls(), 1)
		assert.Equal(t, "123", mockDetector.AddApprovedUserCalls()[0].User.UserID)
		assert.Empty(t, locatorMock.UserIDByNameCalls())
	})
	t.Run("successful update by id", func(t *testing.T) {
		mockDetector.ResetCalls()
		locatorMock.ResetCalls()
		req, err := http.NewRequest("POST", "/users/add", bytes.NewBuffer([]byte(`{"user_id" : "123"}`)))
		require.NoError(t, err)
		rr := httptest.NewRecorder()
		handler := http.HandlerFunc(server.updateApprovedUsersHandler(server.Detector.AddApprovedUser))
		handler.ServeHTTP(rr, req)
		assert.Equal(t, http.StatusOK, rr.Code, "handler returned wrong status code")
		var response struct {
			Updated  bool   `json:"updated"`
			UserID   string `json:"user_id"`
			UserName string `json:"user_name"`
		}
		err = json.Unmarshal(rr.Body.Bytes(), &response)
		require.NoError(t, err)
		assert.True(t, response.Updated)
		assert.Equal(t, "123", response.UserID)
		assert.Empty(t, response.UserName)
		assert.Len(t, mockDetector.AddApprovedUserCalls(), 1)
		assert.Equal(t, "123", mockDetector.AddApprovedUserCalls()[0].User.UserID)
		assert.Empty(t, locatorMock.UserIDByNameCalls())
	})
	t.Run("bad request", func(t *testing.T) {
		mockDetector.ResetCalls()
		reqBody := []byte("bad request")
		req, err := http.NewRequest("POST", "/users/add", bytes.NewBuffer(reqBody))
		require.NoError(t, err)
		rr := httptest.NewRecorder()
		handler := http.HandlerFunc(server.updateApprovedUsersHandler(server.Detector.AddApprovedUser))
		handler.ServeHTTP(rr, req)
		assert.Equal(t, http.StatusBadRequest, rr.Code, "handler returned wrong status code")
	})
}
func TestServer_htmlDetectedSpamHandler(t *testing.T) {
	t.Run("successful rendering", func(t *testing.T) {
		ds := &mocks.DetectedSpamMock{
			ReadFunc: func(ctx context.Context) ([]storage.DetectedSpamInfo, error) {
				ts := time.Now()
				return []storage.DetectedSpamInfo{
					{
						Text:      "spam1 12345'",
						UserID:    12345,
						UserName:  "user1",
						Timestamp: ts,
					},
					{
						Text:      "spam2",
						UserID:    67890,
						UserName:  "user2",
						Timestamp: ts,
					},
				}, nil
			},
		}
		server := NewServer(Config{
			DetectedSpam: ds,
			AppSettings:  &config.Settings{}, // add empty settings to avoid nil pointer in IsOpenAIEnabled
		})
		req, err := http.NewRequest("GET", "/detected_spam", http.NoBody)
		require.NoError(t, err)
		rr := httptest.NewRecorder()
		handler := http.HandlerFunc(server.htmlDetectedSpamHandler)
		handler.ServeHTTP(rr, req)
		assert.Equal(t, http.StatusOK, rr.Code)
		body := rr.Body.String()
		// check main elements
		assert.Contains(t, body, "Detected Spam")
		assert.Contains(t, body, `href="/download/detected_spam"`)
		assert.Contains(t, body, "btn-custom-blue")
		// check data
		assert.Contains(t, body, "spam1 12345")
		assert.Contains(t, body, "user1")
		assert.Contains(t, body, "12345")
		assert.Contains(t, body, "spam2")
		assert.Contains(t, body, "user2")
		assert.Contains(t, body, "67890")
	})
	t.Run("read failure", func(t *testing.T) {
		ds := &mocks.DetectedSpamMock{
			ReadFunc: func(ctx context.Context) ([]storage.DetectedSpamInfo, error) {
				return nil, errors.New("test error")
			},
		}
		server := NewServer(Config{
			DetectedSpam: ds,
			AppSettings:  &config.Settings{}, // add empty settings to avoid nil pointer in IsOpenAIEnabled
		})
		req, err := http.NewRequest("GET", "/detected_spam", http.NoBody)
		require.NoError(t, err)
		rr := httptest.NewRecorder()
		handler := http.HandlerFunc(server.htmlDetectedSpamHandler)
		handler.ServeHTTP(rr, req)
		assert.Equal(t, http.StatusInternalServerError, rr.Code)
	})
}
func TestServer_htmlAddDetectedSpamHandler(t *testing.T) {
	t.Run("successful addition", func(t *testing.T) {
		ds := &mocks.DetectedSpamMock{
			SetAddedToSamplesFlagFunc: func(ctx context.Context, id int64) error {
				return nil
			},
		}
		sf := &mocks.SpamFilterMock{
			UpdateSpamFunc: func(msg string) error {
				return nil
			},
		}
		server := NewServer(Config{DetectedSpam: ds, SpamFilter: sf})
		req, err := http.NewRequest("POST", "/detected_spam/add?id=123&msg=blah", http.NoBody)
		require.NoError(t, err)
		rr := httptest.NewRecorder()
		handler := http.HandlerFunc(server.htmlAddDetectedSpamHandler)
		handler.ServeHTTP(rr, req)
		assert.Equal(t, http.StatusOK, rr.Code)
		assert.Len(t, ds.SetAddedToSamplesFlagCalls(), 1)
		assert.Equal(t, int64(123), ds.SetAddedToSamplesFlagCalls()[0].ID)
		assert.Len(t, sf.UpdateSpamCalls(), 1)
		assert.Equal(t, "blah", sf.UpdateSpamCalls()[0].Msg)
	})
	t.Run("bad request - missing ID", func(t *testing.T) {
		ds := &mocks.DetectedSpamMock{}
		sf := &mocks.SpamFilterMock{}
		server := NewServer(Config{DetectedSpam: ds, SpamFilter: sf})
		req, err := http.NewRequest("POST", "/detected_spam/add?msg=blah", http.NoBody)
		require.NoError(t, err)
		rr := httptest.NewRecorder()
		handler := http.HandlerFunc(server.htmlAddDetectedSpamHandler)
		handler.ServeHTTP(rr, req)
		assert.Contains(t, rr.Header().Get("HX-Retarget"), "#error-message")
		assert.Contains(t, rr.Body.String(), "bad request")
	})
	t.Run("bad request - missing message", func(t *testing.T) {
		ds := &mocks.DetectedSpamMock{}
		sf := &mocks.SpamFilterMock{}
		server := NewServer(Config{DetectedSpam: ds, SpamFilter: sf})
		req, err := http.NewRequest("POST", "/detected_spam/add?id=123", http.NoBody)
		require.NoError(t, err)
		rr := httptest.NewRecorder()
		handler := http.HandlerFunc(server.htmlAddDetectedSpamHandler)
		handler.ServeHTTP(rr, req)
		assert.Contains(t, rr.Header().Get("HX-Retarget"), "#error-message")
		assert.Contains(t, rr.Body.String(), "bad request")
	})
	t.Run("update spam error", func(t *testing.T) {
		ds := &mocks.DetectedSpamMock{}
		sf := &mocks.SpamFilterMock{
			UpdateSpamFunc: func(msg string) error {
				return errors.New("update error")
			},
		}
		server := NewServer(Config{DetectedSpam: ds, SpamFilter: sf})
		req, err := http.NewRequest("POST", "/detected_spam/add?id=123&msg=blah", http.NoBody)
		require.NoError(t, err)
		rr := httptest.NewRecorder()
		handler := http.HandlerFunc(server.htmlAddDetectedSpamHandler)
		handler.ServeHTTP(rr, req)
		assert.Contains(t, rr.Header().Get("HX-Retarget"), "#error-message")
		assert.Contains(t, rr.Body.String(), "can't update spam samples")
	})
	t.Run("set flag error", func(t *testing.T) {
		ds := &mocks.DetectedSpamMock{
			SetAddedToSamplesFlagFunc: func(ctx context.Context, id int64) error {
				return errors.New("flag update error")
			},
		}
		sf := &mocks.SpamFilterMock{
			UpdateSpamFunc: func(msg string) error {
				return nil
			},
		}
		server := NewServer(Config{DetectedSpam: ds, SpamFilter: sf})
		req, err := http.NewRequest("POST", "/detected_spam/add?id=123&msg=blah", http.NoBody)
		require.NoError(t, err)
		rr := httptest.NewRecorder()
		handler := http.HandlerFunc(server.htmlAddDetectedSpamHandler)
		handler.ServeHTTP(rr, req)
		assert.Contains(t, rr.Header().Get("HX-Retarget"), "#error-message")
		assert.Contains(t, rr.Body.String(), "can't update detected spam")
	})
}
func TestServer_GenerateRandomPassword(t *testing.T) {
	res1, err := GenerateRandomPassword(32)
	require.NoError(t, err)
	t.Log(res1)
	assert.Len(t, res1, 32)
	res2, err := GenerateRandomPassword(32)
	require.NoError(t, err)
	t.Log(res2)
	assert.Len(t, res2, 32)
	assert.NotEqual(t, res1, res2)
}
func TestServer_checkHandler_HTMX(t *testing.T) {
	mockDetector := &mocks.DetectorMock{
		CheckFunc: func(req spamcheck.Request) (bool, []spamcheck.Response) {
			return req.Msg == "spam example", []spamcheck.Response{{Spam: req.Msg == "spam example", Name: "test", Details: "result details"}}
		},
		RemoveApprovedUserFunc: func(id string) error {
			return nil
		},
	}
	server := NewServer(Config{
		Detector: mockDetector,
		Version:  "1.0",
	})
	t.Run("HTMX request", func(t *testing.T) {
		form := url.Values{}
		form.Set("msg", "spam example")
		form.Set("user_id", "user123")
		req, err := http.NewRequest("POST", "/check", strings.NewReader(form.Encode()))
		require.NoError(t, err)
		req.Header.Add("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Add("HX-Request", "true") // simulating HTMX request
		rr := httptest.NewRecorder()
		handler := http.HandlerFunc(server.checkMsgHandler)
		handler.ServeHTTP(rr, req)
		assert.Equal(t, http.StatusOK, rr.Code, "handler returned wrong status code")
		// check if the response contains expected HTML snippet
		assert.Contains(t, rr.Body.String(), "strong>Result:</strong> Spam detected", "response should contain spam result")
		assert.Contains(t, rr.Body.String(), "result details")
		assert.Len(t, mockDetector.CheckCalls(), 1)
		assert.Equal(t, "spam example", mockDetector.CheckCalls()[0].Req.Msg)
		assert.Equal(t, "user123", mockDetector.CheckCalls()[0].Req.UserID)
	})
}
func TestServer_htmlSpamCheckHandler(t *testing.T) {
	t.Run("successful template render", func(t *testing.T) {
		server := NewServer(Config{Version: "1.0"})
		rr := httptest.NewRecorder()
		req, err := http.NewRequest("GET", "/", http.NoBody)
		require.NoError(t, err)
		handler := http.HandlerFunc(server.htmlSpamCheckHandler)
		handler.ServeHTTP(rr, req)
		assert.Equal(t, http.StatusOK, rr.Code, "handler should return status OK")
		body := rr.Body.String()
		assert.Contains(t, body, "<title>Checker - TG-Spam</title>", "template should contain the correct title")
		assert.Contains(t, body, "Version: 1.0", "template should contain the correct version")
		assert.Contains(t, body, "<form", "template should contain a form")
	})
	t.Run("template execution error", func(t *testing.T) {
		// save original template and restore after test
		origTmpl := tmpl
		defer func() { tmpl = origTmpl }()
		// create a template with invalid field reference
		badTemplate := template.New("bad")
		badTemplate, err := badTemplate.Parse(`{{.InvalidField}}`)
		require.NoError(t, err)
		tmpl = badTemplate
		server := NewServer(Config{Version: "1.0"})
		rr := httptest.NewRecorder()
		req, err := http.NewRequest("GET", "/", http.NoBody)
		require.NoError(t, err)
		handler := http.HandlerFunc(server.htmlSpamCheckHandler)
		handler.ServeHTTP(rr, req)
		assert.Equal(t, http.StatusInternalServerError, rr.Code, "should return internal server error")
		assert.Contains(t, rr.Body.String(), "Error executing template")
	})
	t.Run("with full config options", func(t *testing.T) {
		server := NewServer(Config{
			Version: "2.0-test",
			AppSettings: &config.Settings{
				Telegram: config.TelegramSettings{
					Group: "test-group",
				},
				Admin: config.AdminSettings{
					AdminGroup: "admin-group",
				},
				SimilarityThreshold: 0.75,
				MinMsgLen:           100,
				ParanoidMode:        true,
			},
		})
		rr := httptest.NewRecorder()
		req, err := http.NewRequest("GET", "/", http.NoBody)
		require.NoError(t, err)
		handler := http.HandlerFunc(server.htmlSpamCheckHandler)
		handler.ServeHTTP(rr, req)
		assert.Equal(t, http.StatusOK, rr.Code, "handler should return status OK")
		body := rr.Body.String()
		assert.Contains(t, body, "Version: 2.0-test", "should contain correct version")
	})
}
func TestServer_htmlManageSamplesHandler(t *testing.T) {
	spamFilterMock := &mocks.SpamFilterMock{
		DynamicSamplesFunc: func() ([]string, []string, error) {
			return []string{"spam1", "spam2"}, []string{"ham1", "ham2"}, nil
		},
	}
	server := NewServer(Config{Version: "1.0", SpamFilter: spamFilterMock})
	rr := httptest.NewRecorder()
	req, err := http.NewRequest("GET", "/manage_samples", http.NoBody)
	require.NoError(t, err)
	handler := http.HandlerFunc(server.htmlManageSamplesHandler)
	handler.ServeHTTP(rr, req)
	assert.Equal(t, http.StatusOK, rr.Code, "handler should return status OK")
	body := rr.Body.String()
	assert.Contains(t, body, "<title>Manage Samples - TG-Spam</title>", "template should contain the correct title")
	assert.Contains(t, body, `<div class="row" id="samples-list">`, "template should contain a samples list")
}
func TestServer_htmlManageUsersHandler(t *testing.T) {
	t.Run("successful rendering", func(t *testing.T) {
		detectorMock := &mocks.DetectorMock{
			ApprovedUsersFunc: func() []approved.UserInfo {
				return []approved.UserInfo{
					{UserID: "user1", UserName: "User One", Timestamp: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)},
					{UserID: "user2", UserName: "User Two", Timestamp: time.Date(2025, 1, 2, 0, 0, 0, 0, time.UTC)},
				}
			},
		}
		server := NewServer(Config{Version: "1.0", Detector: detectorMock})
		rr := httptest.NewRecorder()
		req, err := http.NewRequest("GET", "/manage_users", http.NoBody)
		require.NoError(t, err)
		handler := http.HandlerFunc(server.htmlManageUsersHandler)
		handler.ServeHTTP(rr, req)
		assert.Equal(t, http.StatusOK, rr.Code, "handler should return status OK")
		body := rr.Body.String()
		assert.Contains(t, body, "<title>Manage Users - TG-Spam</title>", "template should contain the correct title")
		assert.Contains(t, body, "<h4>Approved Users (2)</h4>", "template should contain users list with correct count")
		assert.Contains(t, body, "User One", "should contain first user's name")
		assert.Contains(t, body, "User Two", "should contain second user's name")
		assert.Contains(t, body, "user1", "should contain first user's ID")
		assert.Contains(t, body, "user2", "should contain second user's ID")
	})
	t.Run("empty approved users list", func(t *testing.T) {
		detectorMock := &mocks.DetectorMock{
			ApprovedUsersFunc: func() []approved.UserInfo {
				return []approved.UserInfo{}
			},
		}
		server := NewServer(Config{Version: "1.0", Detector: detectorMock})
		rr := httptest.NewRecorder()
		req, err := http.NewRequest("GET", "/manage_users", http.NoBody)
		require.NoError(t, err)
		handler := http.HandlerFunc(server.htmlManageUsersHandler)
		handler.ServeHTTP(rr, req)
		assert.Equal(t, http.StatusOK, rr.Code)
		body := rr.Body.String()
		assert.Contains(t, body, "<h4>Approved Users (0)</h4>", "should show zero users")
	})
	t.Run("template execution error", func(t *testing.T) {
		// save original template and restore after test
		origTmpl := tmpl
		defer func() { tmpl = origTmpl }()
		// create a template with invalid field reference
		badTemplate := template.New("bad")
		badTemplate, err := badTemplate.Parse(`{{.InvalidField}}`)
		require.NoError(t, err)
		tmpl = badTemplate
		detectorMock := &mocks.DetectorMock{
			ApprovedUsersFunc: func() []approved.UserInfo {
				return []approved.UserInfo{{UserID: "123"}}
			},
		}
		server := NewServer(Config{Version: "1.0", Detector: detectorMock})
		rr := httptest.NewRecorder()
		req, err := http.NewRequest("GET", "/manage_users", http.NoBody)
		require.NoError(t, err)
		handler := http.HandlerFunc(server.htmlManageUsersHandler)
		handler.ServeHTTP(rr, req)
		assert.Equal(t, http.StatusInternalServerError, rr.Code)
		assert.Contains(t, rr.Body.String(), "Error executing template")
	})
}
func TestServer_getSettingsHandler(t *testing.T) {
	t.Run("with lua plugins", func(t *testing.T) {
		detectorMock := &mocks.DetectorMock{
			GetLuaPluginNamesFunc: func() []string {
				return []string{"plugin1", "plugin2", "plugin3"}
			},
		}
		appSettings := &config.Settings{
			InstanceID: "test",
			LuaPlugins: config.LuaPluginsSettings{
				Enabled:        true,
				PluginsDir:     "/path/to/plugins",
				EnabledPlugins: []string{"plugin1", "plugin2"},
			},
		}
		server := NewServer(Config{
			Version:     "1.0",
			Detector:    detectorMock,
			AppSettings: appSettings,
		})
		rr := httptest.NewRecorder()
		req, err := http.NewRequest("GET", "/settings", http.NoBody)
		require.NoError(t, err)
		handler := http.HandlerFunc(server.getSettingsHandler)
		handler.ServeHTTP(rr, req)
		assert.Equal(t, http.StatusOK, rr.Code)
		assert.Equal(t, "application/json; charset=utf-8", rr.Header().Get("Content-Type"))
		var resp struct {
			config.Settings
			LuaAvailablePlugins []string `json:"lua_available_plugins"`
		}
		err = json.Unmarshal(rr.Body.Bytes(), &resp)
		require.NoError(t, err)
		assert.Equal(t, "test", resp.InstanceID)
		assert.True(t, resp.LuaPlugins.Enabled)
		assert.Equal(t, "/path/to/plugins", resp.LuaPlugins.PluginsDir)
		assert.Equal(t, []string{"plugin1", "plugin2"}, resp.LuaPlugins.EnabledPlugins, "response preserves user's enabled selection")
		assert.Equal(t, []string{"plugin1", "plugin2", "plugin3"}, resp.LuaAvailablePlugins, "available plugins reported separately")
		assert.Equal(t, []string{"plugin1", "plugin2"}, appSettings.LuaPlugins.EnabledPlugins, "live settings must not be mutated")
		assert.Len(t, detectorMock.GetLuaPluginNamesCalls(), 1)
	})
	t.Run("with lua plugins disabled", func(t *testing.T) {
		detectorMock := &mocks.DetectorMock{
			GetLuaPluginNamesFunc: func() []string {
				return []string{}
			},
		}
		server := NewServer(Config{
			Version:  "1.0",
			Detector: detectorMock,
			AppSettings: &config.Settings{
				InstanceID: "test",
				LuaPlugins: config.LuaPluginsSettings{
					Enabled: false,
				},
			},
		})
		rr := httptest.NewRecorder()
		req, err := http.NewRequest("GET", "/settings", http.NoBody)
		require.NoError(t, err)
		handler := http.HandlerFunc(server.getSettingsHandler)
		handler.ServeHTTP(rr, req)
		assert.Equal(t, http.StatusOK, rr.Code)
		assert.Equal(t, "application/json; charset=utf-8", rr.Header().Get("Content-Type"))
		var resp struct {
			config.Settings
			LuaAvailablePlugins []string `json:"lua_available_plugins"`
		}
		err = json.Unmarshal(rr.Body.Bytes(), &resp)
		require.NoError(t, err)
		assert.Equal(t, "test", resp.InstanceID)
		assert.False(t, resp.LuaPlugins.Enabled)
		assert.Empty(t, resp.LuaPlugins.EnabledPlugins)
		assert.Empty(t, resp.LuaAvailablePlugins)
		assert.Len(t, detectorMock.GetLuaPluginNamesCalls(), 1)
	})
	t.Run("redacts credential fields", func(t *testing.T) {
		detectorMock := &mocks.DetectorMock{
			GetLuaPluginNamesFunc: func() []string { return nil },
		}
		server := NewServer(Config{
			Version:  "1.0",
			Detector: detectorMock,
			AppSettings: &config.Settings{
				InstanceID: "test",
				Telegram:   config.TelegramSettings{Token: "tg-secret"},
				OpenAI:     config.OpenAISettings{Token: "openai-secret"},
				Gemini:     config.GeminiSettings{Token: "gemini-secret"},
				Server:     config.ServerSettings{AuthHash: "$2a$bcrypt-hash"},
			},
		})
		rr := httptest.NewRecorder()
		req, err := http.NewRequest("GET", "/settings", http.NoBody)
		require.NoError(t, err)
		handler := http.HandlerFunc(server.getSettingsHandler)
		handler.ServeHTTP(rr, req)
		assert.Equal(t, http.StatusOK, rr.Code)
		body := rr.Body.String()
		assert.NotContains(t, body, "tg-secret", "telegram token must be redacted")
		assert.NotContains(t, body, "openai-secret", "openai token must be redacted")
		assert.NotContains(t, body, "gemini-secret", "gemini token must be redacted")
		assert.NotContains(t, body, "$2a$bcrypt-hash", "auth hash must be redacted")
	})
	t.Run("nil app settings does not panic", func(t *testing.T) {
		detectorMock := &mocks.DetectorMock{
			GetLuaPluginNamesFunc: func() []string { return nil },
		}
		server := NewServer(Config{
			Version:     "1.0",
			Detector:    detectorMock,
			AppSettings: nil,
		})
		rr := httptest.NewRecorder()
		req, err := http.NewRequest("GET", "/settings", http.NoBody)
		require.NoError(t, err)
		handler := http.HandlerFunc(server.getSettingsHandler)
		require.NotPanics(t, func() { handler.ServeHTTP(rr, req) })
		assert.Equal(t, http.StatusOK, rr.Code)
	})
}
func TestServer_htmlSettingsHandler(t *testing.T) {
	// test without StorageEngine (default case)
	t.Run("without storage engine", func(t *testing.T) {
		detectorMock := &mocks.DetectorMock{
			GetLuaPluginNamesFunc: func() []string {
				return []string{"plugin1", "plugin2", "plugin3"}
			},
		}
		server := NewServer(Config{
			Version:  "1.0",
			Detector: detectorMock,
			AppSettings: &config.Settings{
				Admin: config.AdminSettings{
					SuperUsers: []string{"user1", "user2"},
				},
				MinMsgLen: 150,
			},
		})
		rr := httptest.NewRecorder()
		req, err := http.NewRequest("GET", "/settings", http.NoBody)
		require.NoError(t, err)
		handler := http.HandlerFunc(server.htmlSettingsHandler)
		handler.ServeHTTP(rr, req)
		assert.Equal(t, http.StatusOK, rr.Code, "handler should return status OK")
		body := rr.Body.String()
		assert.Contains(t, body, "<title>Settings - TG-Spam</title>", "template should contain the correct title")
		assert.Contains(t, body, "Database")
		assert.Contains(t, body, "Not connected", "Should show database is not connected")
		assert.Contains(t, body, "Backup")
		assert.Contains(t, body, "System Status")
		assert.Contains(t, body, "Spam Detection")
	})
	// test with StorageEngine
	t.Run("with SQL storage engine", func(t *testing.T) {
		sqlEngine := &mocks.StorageEngineMock{}
		detectorMock := &mocks.DetectorMock{
			GetLuaPluginNamesFunc: func() []string {
				return []string{"plugin1", "plugin2", "plugin3"}
			},
		}
		server := NewServer(Config{
			Version:       "1.0",
			StorageEngine: sqlEngine,
			Detector:      detectorMock,
			AppSettings: &config.Settings{
				Admin: config.AdminSettings{
					SuperUsers: []string{"user1", "user2"},
				},
				MinMsgLen: 150,
			},
		})
		rr := httptest.NewRecorder()
		req, err := http.NewRequest("GET", "/settings", http.NoBody)
		require.NoError(t, err)
		handler := http.HandlerFunc(server.htmlSettingsHandler)
		handler.ServeHTTP(rr, req)
		assert.Equal(t, http.StatusOK, rr.Code, "handler should return status OK")
		body := rr.Body.String()
		assert.Contains(t, body, "<title>Settings - TG-Spam</title>", "template should contain the correct title")
		assert.Contains(t, body, "Connected", "Should show database is connected")
		assert.Len(t, detectorMock.GetLuaPluginNamesCalls(), 1, "GetLuaPluginNames should be called")
	})
	t.Run("cas row", func(t *testing.T) {
		tests := []struct {
			name, api, token, row string
		}{
			{name: "url without token", api: "https://api.cas.chat", row: "<th>CAS Enabled</th><td>true (inactive, no token)</td>"},
			{name: "url with token", api: "https://api.cas.chat", token: "cas-secret", row: "<th>CAS Enabled</th><td>true</td>"},
			{name: "no url", row: "<th>CAS Enabled</th><td>false</td>"},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				detectorMock := &mocks.DetectorMock{GetLuaPluginNamesFunc: func() []string { return nil }}
				server := NewServer(Config{Version: "1.0", Detector: detectorMock,
					AppSettings: &config.Settings{CAS: config.CASSettings{API: tt.api, Token: tt.token}}})
				rr := httptest.NewRecorder()
				req, err := http.NewRequest("GET", "/settings", http.NoBody)
				require.NoError(t, err)
				http.HandlerFunc(server.htmlSettingsHandler).ServeHTTP(rr, req)
				require.Equal(t, http.StatusOK, rr.Code)
				assert.Contains(t, rr.Body.String(), tt.row)
				assert.NotContains(t, rr.Body.String(), "cas-secret")
			})
		}
	})
	// test with non-SQL StorageEngine
	t.Run("with non-SQL storage engine", func(t *testing.T) {
		mockEngine := &mocks.StorageEngineMock{}
		detectorMock := &mocks.DetectorMock{
			GetLuaPluginNamesFunc: func() []string {
				return []string{"plugin1", "plugin2", "plugin3"}
			},
		}
		server := NewServer(Config{
			Version:       "1.0",
			StorageEngine: mockEngine,
			Detector:      detectorMock,
			AppSettings: &config.Settings{
				Admin: config.AdminSettings{
					SuperUsers: []string{"user1", "user2"},
				},
				MinMsgLen: 150,
			},
		})
		rr := httptest.NewRecorder()
		req, err := http.NewRequest("GET", "/settings", http.NoBody)
		require.NoError(t, err)
		handler := http.HandlerFunc(server.htmlSettingsHandler)
		handler.ServeHTTP(rr, req)
		assert.Equal(t, http.StatusOK, rr.Code, "handler should return status OK")
		body := rr.Body.String()
		assert.Contains(t, body, "Connected (unknown type)", "Should show connected with unknown type")
		assert.Contains(t, body, "Unknown", "Should show unknown database type")
		assert.Len(t, detectorMock.GetLuaPluginNamesCalls(), 1, "GetLuaPluginNames should be called")
	})
	t.Run("config db mode warning separates auth hash from service tokens", func(t *testing.T) {
		detectorMock := &mocks.DetectorMock{
			GetLuaPluginNamesFunc: func() []string { return nil },
		}
		server := NewServer(Config{
			Version:      "1.0",
			Detector:     detectorMock,
			ConfigDBMode: true,
			AppSettings:  &config.Settings{MinMsgLen: 150},
		})
		rr := httptest.NewRecorder()
		req, err := http.NewRequest("GET", "/settings", http.NoBody)
		require.NoError(t, err)
		http.HandlerFunc(server.htmlSettingsHandler).ServeHTTP(rr, req)
		assert.Equal(t, http.StatusOK, rr.Code)

		body := rr.Body.String()
		assert.Contains(t, body, "The web auth hash is re-read on every request, so it rotates immediately",
			"auth hash is the only credential reload picks up")
		assert.Contains(t, body, "Telegram, OpenAI and Gemini tokens",
			"service tokens must be named as needing a restart")
		assert.NotContains(t, body, "credential rotations apply immediately",
			"the telegram and llm clients are built once at startup and reload does not rebuild them")
	})

	// test execution error
	t.Run("template execution error", func(t *testing.T) {
		// save original template and restore after test
		origTmpl := tmpl
		defer func() { tmpl = origTmpl }()
		// replace template with one that will error
		badTemplate := template.New("bad")
		badTemplate, err := badTemplate.Parse(`{{.InvalidField}}`)
		require.NoError(t, err)
		tmpl = badTemplate
		detectorMock := &mocks.DetectorMock{
			GetLuaPluginNamesFunc: func() []string {
				return []string{"plugin1", "plugin2", "plugin3"}
			},
		}
		server := NewServer(Config{
			Version:  "1.0",
			Detector: detectorMock,
		})
		rr := httptest.NewRecorder()
		req, err := http.NewRequest("GET", "/settings", http.NoBody)
		require.NoError(t, err)
		handler := http.HandlerFunc(server.htmlSettingsHandler)
		handler.ServeHTTP(rr, req)
		assert.Equal(t, http.StatusInternalServerError, rr.Code, "should return internal server error")
		assert.Len(t, detectorMock.GetLuaPluginNamesCalls(), 1, "GetLuaPluginNames should be called")
	})
}

func TestHtmlSettingsHandler_RendersAllNewSections(t *testing.T) {
	detectorMock := &mocks.DetectorMock{
		GetLuaPluginNamesFunc: func() []string { return []string{} },
	}

	appSettings := &config.Settings{
		Meta: config.MetaSettings{
			LinksLimit:      2,
			MentionsLimit:   3,
			UsernameSymbols: "!",
			ContactOnly:     true,
			Giveaway:        true,
		},
		Gemini: config.GeminiSettings{
			Token:              "g-token",
			Veto:               true,
			Model:              "gemini-2.5-pro",
			HistorySize:        7,
			CheckShortMessages: true,
			CustomPrompts:      []string{"gprompt-a", "gprompt-b"},
		},
		LLM:        config.LLMSettings{Consensus: "all", RequestTimeout: 45 * time.Second},
		Duplicates: config.DuplicatesSettings{Threshold: 3, Window: 2 * time.Minute},
		Report:     config.ReportSettings{Enabled: true, Threshold: 5, AutoBanThreshold: 10, RateLimit: 20, RatePeriod: time.Hour},
		Delete:     config.DeleteSettings{JoinMessages: true, LeaveMessages: true},

		AggressiveCleanup:      true,
		AggressiveCleanupLimit: 50,
	}

	server := NewServer(Config{
		Version:     "1.0",
		Detector:    detectorMock,
		BotUsername: "tg_spam_bot",
		AppSettings: appSettings,
	})

	rr := httptest.NewRecorder()
	req, err := http.NewRequest("GET", "/settings", http.NoBody)
	require.NoError(t, err)
	http.HandlerFunc(server.htmlSettingsHandler).ServeHTTP(rr, req)

	require.Equal(t, http.StatusOK, rr.Code, "template must render without error")
	body := rr.Body.String()

	// new sections/groups surfaced by master that must appear after the merge
	sentinels := []string{
		"Gemini Integration Settings", // gemini tab heading
		"gemini-2.5-pro",              // promoted Gemini.Model value
		"gprompt-a",                   // promoted Gemini.CustomPrompts entry
		"LLM Consensus",               // LLM row label
		"Meta Contact Only",           // meta.ContactOnly row label
		"Meta Giveaway",               // meta.Giveaway row label
		"tg_spam_bot",                 // BotUsername in dm-users panel
		"Don't know your ID?",         // dm-users panel anchor
	}
	for _, s := range sentinels {
		assert.Contains(t, body, s, "rendered settings page must contain %q", s)
	}
}

func TestServer_StaticFiles(t *testing.T) {
	// setup necessary mocks
	mockDetector := &mocks.DetectorMock{
		CheckFunc: func(req spamcheck.Request) (bool, []spamcheck.Response) {
			return false, []spamcheck.Response{{Details: "not spam"}}
		},
		ApprovedUsersFunc: func() []approved.UserInfo {
			return []approved.UserInfo{}
		},
	}
	mockSpamFilter := &mocks.SpamFilterMock{}
	detectedSpamMock := &mocks.DetectedSpamMock{}
	server := NewServer(Config{
		Version:      "1.0",
		Detector:     mockDetector,
		SpamFilter:   mockSpamFilter,
		DetectedSpam: detectedSpamMock,
	})
	ts := httptest.NewServer(server.routes(routegroup.New(http.NewServeMux())))
	defer ts.Close()
	tests := []struct {
		name        string
		path        string
		contentType string
		contains    string // for text files like CSS
		cache       string
		gzipped     bool
	}{
		{
			name:        "styles.css",
			path:        "/styles.css",
			contentType: "text/css; charset=utf-8",
			contains:    "body",
		},
		{
			name:        "logo.png",
			path:        "/logo.png",
			contentType: "image/png",
		},
		{
			name:        "spinner.svg",
			path:        "/spinner.svg",
			contentType: "image/svg+xml",
		},
		{
			name:        "bootstrap css",
			path:        "/lib/bootstrap-5.1.0.min.css",
			contentType: "text/css; charset=utf-8",
			contains:    "Bootstrap v5.1.0",
			cache:       "max-age=31536000, immutable",
			gzipped:     true,
		},
		{
			name:        "bootstrap js",
			path:        "/lib/bootstrap-5.1.0.bundle.min.js",
			contentType: "text/javascript; charset=utf-8",
			contains:    "Bootstrap v5.1.0",
			cache:       "max-age=31536000, immutable",
			gzipped:     true,
		},
		{
			name:        "bootstrap icons css",
			path:        "/lib/bootstrap-icons-1.11.3.css",
			contentType: "text/css; charset=utf-8",
			contains:    `url("./fonts/bootstrap-icons.woff2?dd67030699838ea613ee6dbda90effa6")`,
			cache:       "max-age=31536000, immutable",
			gzipped:     true,
		},
		{
			name:        "bootstrap icons woff2 font",
			path:        "/lib/fonts/bootstrap-icons.woff2?dd67030699838ea613ee6dbda90effa6",
			contentType: "font/woff2",
			cache:       "max-age=31536000, immutable",
		},
		{
			name:        "bootstrap icons woff font",
			path:        "/lib/fonts/bootstrap-icons.woff?dd67030699838ea613ee6dbda90effa6",
			contentType: "font/woff",
			cache:       "max-age=31536000, immutable",
		},
		{
			name:        "htmx",
			path:        "/lib/htmx-2.0.10.min.js",
			contentType: "text/javascript; charset=utf-8",
			contains:    `version:"2.0.10"`,
			cache:       "max-age=31536000, immutable",
			gzipped:     true,
		},
		{
			name:        "file in lib outside the allow-list",
			path:        "/lib/htmx-LICENSE",
			contentType: "",
		},
		{
			name:        "lib directory listing",
			path:        "/lib/",
			contentType: "",
		},
		{
			name:        "non-existent file",
			path:        "/non-existent.txt",
			contentType: "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp, err := http.Get(ts.URL + tt.path)
			require.NoError(t, err)
			defer resp.Body.Close()
			assert.Equal(t, tt.cache, resp.Header.Get("Cache-Control"))
			if tt.contentType == "" {
				assert.Equal(t, http.StatusNotFound, resp.StatusCode, "should return 404 for non-existent files")
				return
			}
			assert.Equal(t, http.StatusOK, resp.StatusCode, "should return OK")
			assert.Equal(t, tt.gzipped, resp.Uncompressed, "http client reports a gzipped response it unpacked")
			assert.Equal(t, tt.contentType, resp.Header.Get("Content-Type"), "should return correct content type")
			if tt.contains != "" {
				body, err := io.ReadAll(resp.Body)
				require.NoError(t, err)
				assert.Contains(t, string(body), tt.contains, "response should contain expected content")
			}
		})
	}
	t.Run("disallow access to other files", func(t *testing.T) {
		resp, err := http.Get(ts.URL + "/assets/some.html")
		require.NoError(t, err)
		defer resp.Body.Close()
		assert.Equal(t, http.StatusNotFound, resp.StatusCode, "should not allow access to other files")
	})
	t.Run("page head loads only files the server has", func(t *testing.T) {
		resp, err := http.Get(ts.URL + "/")
		require.NoError(t, err)
		defer resp.Body.Close()
		require.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Empty(t, resp.Header.Get("Cache-Control"))
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		head, _, found := strings.Cut(string(body), "</head>")
		require.True(t, found)

		refs := regexp.MustCompile(`(?:src|href)="([^"]*)"`).FindAllStringSubmatch(head, -1)
		require.Len(t, refs, 5)
		for _, ref := range refs {
			assert.NotContains(t, ref[1], "//", "must not point to another host")
			fileResp, err := http.Get(ts.URL + "/" + strings.TrimPrefix(ref[1], "/"))
			require.NoError(t, err)
			fileResp.Body.Close()
			assert.Equal(t, http.StatusOK, fileResp.StatusCode, ref[1])
		}
	})
}
func TestServer_getDynamicSamplesHandler(t *testing.T) {
	t.Run("successful response", func(t *testing.T) {
		mockSpamFilter := &mocks.SpamFilterMock{
			DynamicSamplesFunc: func() ([]string, []string, error) {
				return []string{"spam1", "spam2"}, []string{"ham1", "ham2"}, nil
			},
		}
		server := NewServer(Config{SpamFilter: mockSpamFilter})
		req, err := http.NewRequest("GET", "/samples", http.NoBody)
		require.NoError(t, err)
		rr := httptest.NewRecorder()
		handler := http.HandlerFunc(server.getDynamicSamplesHandler)
		handler.ServeHTTP(rr, req)
		assert.Equal(t, http.StatusOK, rr.Code)
		assert.Equal(t, "application/json; charset=utf-8", rr.Header().Get("Content-Type"))
		var response struct {
			Spam []string `json:"spam"`
			Ham  []string `json:"ham"`
		}
		err = json.Unmarshal(rr.Body.Bytes(), &response)
		require.NoError(t, err)
		assert.Equal(t, []string{"spam1", "spam2"}, response.Spam)
		assert.Equal(t, []string{"ham1", "ham2"}, response.Ham)
	})
	t.Run("error response", func(t *testing.T) {
		mockSpamFilter := &mocks.SpamFilterMock{
			DynamicSamplesFunc: func() ([]string, []string, error) {
				return nil, nil, errors.New("test error")
			},
		}
		server := NewServer(Config{SpamFilter: mockSpamFilter})
		req, err := http.NewRequest("GET", "/samples", http.NoBody)
		require.NoError(t, err)
		rr := httptest.NewRecorder()
		handler := http.HandlerFunc(server.getDynamicSamplesHandler)
		handler.ServeHTTP(rr, req)
		assert.Equal(t, http.StatusInternalServerError, rr.Code)
		assert.Equal(t, "application/json; charset=utf-8", rr.Header().Get("Content-Type"))
		var response struct {
			Error   string `json:"error"`
			Details string `json:"details"`
		}
		err = json.Unmarshal(rr.Body.Bytes(), &response)
		require.NoError(t, err)
		assert.Equal(t, "can't get dynamic samples", response.Error)
		assert.Equal(t, "test error", response.Details)
	})
}
func Test_downloadSampleHandler(t *testing.T) {
	mockSpamFilter := &mocks.SpamFilterMock{
		DynamicSamplesFunc: func() ([]string, []string, error) {
			return []string{"spam1", "spam2"}, []string{"ham1", "ham2"}, nil
		},
	}
	server := NewServer(Config{
		SpamFilter: mockSpamFilter,
	})
	t.Run("successful spam response", func(t *testing.T) {
		req, err := http.NewRequest("GET", "/download/spam", http.NoBody)
		require.NoError(t, err)
		rr := httptest.NewRecorder()
		handler := server.downloadSampleHandler(func(spam, ham []string) ([]string, string) {
			return spam, "spam.txt"
		})
		handler.ServeHTTP(rr, req)
		assert.Equal(t, http.StatusOK, rr.Code)
		assert.Equal(t, "text/plain; charset=utf-8", rr.Header().Get("Content-Type"))
		assert.Contains(t, rr.Header().Get("Content-Disposition"), "attachment; filename=\"spam.txt\"")
	})
	t.Run("successful ham response", func(t *testing.T) {
		req, err := http.NewRequest("GET", "/download/ham", http.NoBody)
		require.NoError(t, err)
		rr := httptest.NewRecorder()
		handler := server.downloadSampleHandler(func(spam, ham []string) ([]string, string) {
			return spam, "ham.txt"
		})
		handler.ServeHTTP(rr, req)
		assert.Equal(t, http.StatusOK, rr.Code)
		assert.Equal(t, "text/plain; charset=utf-8", rr.Header().Get("Content-Type"))
		assert.Contains(t, rr.Header().Get("Content-Disposition"), "attachment; filename=\"ham.txt\"")
	})
	t.Run("error handling", func(t *testing.T) {
		mockSpamFilter.DynamicSamplesFunc = func() ([]string, []string, error) {
			return nil, nil, errors.New("test error")
		}
		req, err := http.NewRequest("GET", "/download/ham", http.NoBody)
		require.NoError(t, err)
		rr := httptest.NewRecorder()
		handler := server.downloadSampleHandler(func(spam, ham []string) ([]string, string) {
			return spam, "ham.txt"
		})
		handler.ServeHTTP(rr, req)
		assert.Equal(t, http.StatusInternalServerError, rr.Code)
		var response struct {
			Error   string `json:"error"`
			Details string `json:"details"`
		}
		err = json.Unmarshal(rr.Body.Bytes(), &response)
		require.NoError(t, err)
		assert.Equal(t, "can't get dynamic samples", response.Error)
		assert.Equal(t, "test error", response.Details)
	})
}
func TestServer_reloadDynamicSamplesHandler(t *testing.T) {
	mockSpamFilter := &mocks.SpamFilterMock{
		ReloadSamplesFunc: func() error {
			return nil // simulate successful reload
		},
	}
	server := NewServer(Config{
		SpamFilter: mockSpamFilter,
	})
	t.Run("successful reload", func(t *testing.T) {
		req, err := http.NewRequest("PUT", "/samples", http.NoBody)
		require.NoError(t, err)
		rr := httptest.NewRecorder()
		handler := http.HandlerFunc(server.reloadDynamicSamplesHandler)
		handler.ServeHTTP(rr, req)
		assert.Equal(t, http.StatusOK, rr.Code)
		var response struct {
			Reloaded bool `json:"reloaded"`
		}
		err = json.Unmarshal(rr.Body.Bytes(), &response)
		require.NoError(t, err)
		assert.True(t, response.Reloaded)
	})
	t.Run("error during reload", func(t *testing.T) {
		mockSpamFilter.ReloadSamplesFunc = func() error {
			return errors.New("test error") // simulate error during reload
		}
		req, err := http.NewRequest("PUT", "/samples", http.NoBody)
		require.NoError(t, err)
		rr := httptest.NewRecorder()
		handler := http.HandlerFunc(server.reloadDynamicSamplesHandler)
		handler.ServeHTTP(rr, req)
		assert.Equal(t, http.StatusInternalServerError, rr.Code)
		var response struct {
			Error   string `json:"error"`
			Details string `json:"details"`
		}
		err = json.Unmarshal(rr.Body.Bytes(), &response)
		require.NoError(t, err)
		assert.Equal(t, "can't reload samples", response.Error)
		assert.Equal(t, "test error", response.Details)
	})
}

// TestServer_formatDuration tests the formatDuration function in webapi.go
func TestServer_formatDuration(t *testing.T) {
	tests := []struct {
		name string
		dur  time.Duration
		want string
	}{
		{"Minutes only", 5 * time.Minute, "5m"},
		{"Hours and minutes", 2*time.Hour + 30*time.Minute, "2h 30m"},
		{"Days, hours, minutes", 4*24*time.Hour + 2*time.Hour + 5*time.Minute, "4d 2h 5m"},
		{"Zero", 0, "0m"},
		{"Just seconds", 30 * time.Second, "0m"},
		{"Large duration", 100*24*time.Hour + 12*time.Hour + 45*time.Minute, "100d 12h 45m"},
		{"Exactly one day", 24 * time.Hour, "1d 0h 0m"},
		{"Exactly one hour", 1 * time.Hour, "1h 0m"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := formatDuration(tt.dur)
			assert.Equal(t, tt.want, s)
		})
	}
}
func TestServer_reverseSamples(t *testing.T) {
	tests := []struct {
		name    string
		spam    []string
		ham     []string
		revSpam []string
		revHam  []string
	}{
		{
			name:    "Empty slices",
			spam:    []string{},
			ham:     []string{},
			revSpam: []string{},
			revHam:  []string{},
		},
		{
			name:    "Single element slices",
			spam:    []string{"a"},
			ham:     []string{"1"},
			revSpam: []string{"a"},
			revHam:  []string{"1"},
		},
		{
			name:    "Multiple elements",
			spam:    []string{"a", "b", "c"},
			ham:     []string{"1", "2", "3"},
			revSpam: []string{"c", "b", "a"},
			revHam:  []string{"3", "2", "1"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &Server{}
			gotSpam, gotHam := s.reverseSamples(tt.spam, tt.ham)
			assert.Equal(t, tt.revSpam, gotSpam)
			assert.Equal(t, tt.revHam, gotHam)
		})
	}
}
func TestServer_renderSamples(t *testing.T) {
	t.Run("successful rendering", func(t *testing.T) {
		mockSpamFilter := &mocks.SpamFilterMock{
			DynamicSamplesFunc: func() ([]string, []string, error) {
				return []string{"spam1", "spam2"}, []string{"ham1", "ham2"}, nil
			},
		}
		server := NewServer(Config{SpamFilter: mockSpamFilter})
		w := httptest.NewRecorder()
		server.renderSamples(w, "samples_list")
		assert.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, "text/html; charset=utf-8", w.Header().Get("Content-Type"))
		t.Log(w.Body.String())
		assert.Contains(t, w.Body.String(), "Spam Samples (2)")
		assert.Contains(t, w.Body.String(), "spam1")
		assert.Contains(t, w.Body.String(), "spam2")
		assert.Contains(t, w.Body.String(), "Ham Samples (2)")
		assert.Contains(t, w.Body.String(), "ham1")
		assert.Contains(t, w.Body.String(), "ham2")
	})
	t.Run("empty samples", func(t *testing.T) {
		mockSpamFilter := &mocks.SpamFilterMock{
			DynamicSamplesFunc: func() ([]string, []string, error) {
				return []string{}, []string{}, nil
			},
		}
		server := NewServer(Config{SpamFilter: mockSpamFilter})
		w := httptest.NewRecorder()
		server.renderSamples(w, "samples_list")
		assert.Equal(t, http.StatusOK, w.Code)
		body := w.Body.String()
		assert.Contains(t, body, "Spam Samples (0)")
		assert.Contains(t, body, "Ham Samples (0)")
	})
	t.Run("DynamicSamples error", func(t *testing.T) {
		mockSpamFilter := &mocks.SpamFilterMock{
			DynamicSamplesFunc: func() ([]string, []string, error) {
				return nil, nil, errors.New("sample fetch error")
			},
		}
		server := NewServer(Config{SpamFilter: mockSpamFilter})
		w := httptest.NewRecorder()
		server.renderSamples(w, "samples_list")
		assert.Equal(t, http.StatusInternalServerError, w.Code)
		assert.Equal(t, "application/json; charset=utf-8", w.Header().Get("Content-Type"))
		var response map[string]any
		err := json.Unmarshal(w.Body.Bytes(), &response)
		require.NoError(t, err)
		assert.Equal(t, "can't fetch samples", response["error"])
	})
	t.Run("template execution error", func(t *testing.T) {
		// save original template and restore after test
		origTmpl := tmpl
		defer func() { tmpl = origTmpl }()
		badTemplate := template.New("bad")
		badTemplate, err := badTemplate.Parse(`{{.InvalidField}}`)
		require.NoError(t, err)
		tmpl = badTemplate
		mockSpamFilter := &mocks.SpamFilterMock{
			DynamicSamplesFunc: func() ([]string, []string, error) {
				return []string{"spam1"}, []string{"ham1"}, nil
			},
		}
		server := NewServer(Config{SpamFilter: mockSpamFilter})
		w := httptest.NewRecorder()
		server.renderSamples(w, "samples_list")
		assert.Equal(t, http.StatusInternalServerError, w.Code)
		assert.Equal(t, "application/json; charset=utf-8", w.Header().Get("Content-Type"))
		var response map[string]any
		err = json.Unmarshal(w.Body.Bytes(), &response)
		require.NoError(t, err)
		assert.Equal(t, "can't execute template", response["error"])
	})
}
func TestServer_downloadDetectedSpamHandler(t *testing.T) {
	testTime := time.Date(2025, 1, 25, 10, 0, 0, 0, time.UTC)
	t.Run("successful download", func(t *testing.T) {
		ds := &mocks.DetectedSpamMock{
			ReadFunc: func(ctx context.Context) ([]storage.DetectedSpamInfo, error) {
				return []storage.DetectedSpamInfo{
					{
						ID:        123,
						GID:       "gid123",
						Text:      "spam example",
						UserID:    123,
						UserName:  "user",
						Checks:    []spamcheck.Response{{Spam: true, Name: "test", Details: "details"}},
						Timestamp: testTime,
					},
				}, nil
			},
		}
		server := NewServer(Config{
			DetectedSpam: ds,
			AppSettings:  &config.Settings{}, // add empty settings to avoid nil pointer in IsOpenAIEnabled
		})
		req, err := http.NewRequest("GET", "/download/detected_spam", http.NoBody)
		require.NoError(t, err)
		rr := httptest.NewRecorder()
		handler := http.HandlerFunc(server.downloadDetectedSpamHandler)
		handler.ServeHTTP(rr, req)
		t.Run("verify headers", func(t *testing.T) {
			assert.Equal(t, http.StatusOK, rr.Code)
			assert.Equal(t, "application/x-jsonlines", rr.Header().Get("Content-Type"))
			assert.Contains(t, rr.Header().Get("Content-Disposition"), "detected_spam.jsonl")
		})
		t.Run("verify content", func(t *testing.T) {
			var info struct {
				ID        int64                `json:"id"`
				GID       string               `json:"gid"`
				Text      string               `json:"text"`
				UserID    int64                `json:"user_id"`
				UserName  string               `json:"user_name"`
				Timestamp time.Time            `json:"timestamp"`
				Added     bool                 `json:"added"`
				Checks    []spamcheck.Response `json:"checks"`
			}
			err = json.Unmarshal([]byte(strings.TrimSpace(rr.Body.String())), &info)
			require.NoError(t, err)
			assert.Equal(t, int64(123), info.ID)
			assert.Equal(t, "gid123", info.GID)
			assert.Equal(t, "spam example", info.Text)
			assert.Equal(t, int64(123), info.UserID)
			assert.Equal(t, "user", info.UserName)
			assert.Equal(t, testTime, info.Timestamp)
			require.Len(t, info.Checks, 1)
			assert.Equal(t, "test", info.Checks[0].Name)
			assert.Equal(t, "details", info.Checks[0].Details)
			assert.True(t, info.Checks[0].Spam)
		})
	})
	t.Run("multiple entries", func(t *testing.T) {
		ds := &mocks.DetectedSpamMock{
			ReadFunc: func(ctx context.Context) ([]storage.DetectedSpamInfo, error) {
				return []storage.DetectedSpamInfo{
					{ID: 1, Text: "first"},
					{ID: 2, Text: "second"},
				}, nil
			},
		}
		server := NewServer(Config{
			DetectedSpam: ds,
			AppSettings:  &config.Settings{}, // add empty settings to avoid nil pointer in IsOpenAIEnabled
		})
		req, err := http.NewRequest("GET", "/download/detected_spam", http.NoBody)
		require.NoError(t, err)
		rr := httptest.NewRecorder()
		handler := http.HandlerFunc(server.downloadDetectedSpamHandler)
		handler.ServeHTTP(rr, req)
		assert.Equal(t, http.StatusOK, rr.Code)
		lines := strings.Split(strings.TrimSpace(rr.Body.String()), "\n")
		assert.Len(t, lines, 2)
		for i, line := range lines {
			var info struct {
				ID    int64  `json:"id"`
				Text  string `json:"text"`
				Added bool   `json:"added"`
			}
			err = json.Unmarshal([]byte(line), &info)
			require.NoError(t, err)
			assert.Equal(t, int64(i+1), info.ID)
			assert.Equal(t, []string{"first", "second"}[i], info.Text)
		}
	})
	t.Run("error handling", func(t *testing.T) {
		ds := &mocks.DetectedSpamMock{
			ReadFunc: func(ctx context.Context) ([]storage.DetectedSpamInfo, error) {
				return nil, errors.New("test error")
			},
		}
		server := NewServer(Config{
			DetectedSpam: ds,
			AppSettings:  &config.Settings{}, // add empty settings to avoid nil pointer in IsOpenAIEnabled
		})
		req, err := http.NewRequest("GET", "/download/detected_spam", http.NoBody)
		require.NoError(t, err)
		rr := httptest.NewRecorder()
		handler := http.HandlerFunc(server.downloadDetectedSpamHandler)
		handler.ServeHTTP(rr, req)
		assert.Equal(t, http.StatusInternalServerError, rr.Code)
		assert.Equal(t, "application/json; charset=utf-8", rr.Header().Get("Content-Type"))
		var resp struct {
			Error   string `json:"error"`
			Details string `json:"details"`
		}
		err = json.Unmarshal(rr.Body.Bytes(), &resp)
		require.NoError(t, err)
		assert.Equal(t, "can't get detected spam", resp.Error)
		assert.Equal(t, "test error", resp.Details)
	})
}
func TestServer_downloadBackupHandler(t *testing.T) {
	t.Run("successful backup with gzip", func(t *testing.T) {
		mockStorageEngine := &mocks.StorageEngineMock{
			BackupFunc: func(ctx context.Context, w io.Writer) error {
				_, err := w.Write([]byte("-- SQL backup test content"))
				return err
			},
		}
		srv := NewServer(Config{
			StorageEngine: mockStorageEngine,
		})
		req := httptest.NewRequest("GET", "/download/backup", http.NoBody)
		w := httptest.NewRecorder()
		srv.downloadBackupHandler(w, req)
		resp := w.Result()
		defer resp.Body.Close()
		// check headers
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Equal(t, "application/octet-stream", resp.Header.Get("Content-Type"), "content type should be binary")
		assert.Contains(t, resp.Header.Get("Content-Disposition"), "attachment; filename=")
		assert.Contains(t, resp.Header.Get("Content-Disposition"), ".sql.gz")
		// read the content
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		// verify it's actually gzipped data by trying to decompress it
		gzipReader, err := gzip.NewReader(bytes.NewReader(body))
		require.NoError(t, err, "Content should be properly gzipped")
		defer gzipReader.Close()
		decompressedContent, err := io.ReadAll(gzipReader)
		require.NoError(t, err)
		assert.Contains(t, string(decompressedContent), "-- SQL backup test content")
	})
	t.Run("nil storage engine", func(t *testing.T) {
		srv := NewServer(Config{
			StorageEngine: nil,
		})
		req := httptest.NewRequest("GET", "/download/backup", http.NoBody)
		w := httptest.NewRecorder()
		srv.downloadBackupHandler(w, req)
		resp := w.Result()
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		assert.Equal(t, http.StatusInternalServerError, resp.StatusCode)
		assert.Contains(t, string(body), "storage engine not available")
	})
}
func TestServer_downloadExportToPostgresHandler(t *testing.T) {
	t.Run("successful export with sqlite engine", func(t *testing.T) {
		mockStorage := &mocks.StorageEngineMock{
			TypeFunc: func() engine.Type {
				return engine.Sqlite // return the string representation of Sqlite type
			},
			BackupSqliteAsPostgresFunc: func(ctx context.Context, w io.Writer) error {
				_, err := w.Write([]byte("-- SQLite to PostgreSQL export test content"))
				return err
			},
		}
		srv := NewServer(Config{
			StorageEngine: mockStorage,
		})
		req := httptest.NewRequest("GET", "/download/export-to-postgres", http.NoBody)
		w := httptest.NewRecorder()
		srv.downloadExportToPostgresHandler(w, req)
		resp := w.Result()
		defer resp.Body.Close()
		// check headers
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Equal(t, "application/octet-stream", resp.Header.Get("Content-Type"), "content type should be binary")
		assert.Contains(t, resp.Header.Get("Content-Disposition"), "attachment; filename=")
		assert.Contains(t, resp.Header.Get("Content-Disposition"), "tg-spam-sqlite-to-postgres")
		assert.Contains(t, resp.Header.Get("Content-Disposition"), ".sql.gz")
		// read the content
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		// verify it's actually gzipped data by trying to decompress it
		gzipReader, err := gzip.NewReader(bytes.NewReader(body))
		require.NoError(t, err, "Content should be properly gzipped")
		defer gzipReader.Close()
		decompressedContent, err := io.ReadAll(gzipReader)
		require.NoError(t, err)
		assert.Contains(t, string(decompressedContent), "-- SQLite to PostgreSQL export test content")
	})
	t.Run("non-sqlite engine", func(t *testing.T) {
		mockStorage := &mocks.StorageEngineMock{
			TypeFunc: func() engine.Type {
				return engine.Postgres // return the string representation of Postgres type
			},
		}
		srv := NewServer(Config{
			StorageEngine: mockStorage,
		})
		req := httptest.NewRequest("GET", "/download/export-to-postgres", http.NoBody)
		w := httptest.NewRecorder()
		srv.downloadExportToPostgresHandler(w, req)
		resp := w.Result()
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
		assert.Contains(t, string(body), "source database must be SQLite")
	})
	t.Run("nil storage engine", func(t *testing.T) {
		srv := NewServer(Config{
			StorageEngine: nil,
		})
		req := httptest.NewRequest("GET", "/download/export-to-postgres", http.NoBody)
		w := httptest.NewRecorder()
		srv.downloadExportToPostgresHandler(w, req)
		resp := w.Result()
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		assert.Equal(t, http.StatusInternalServerError, resp.StatusCode)
		assert.Contains(t, string(body), "storage engine not available")
	})
}

// Additional test cases for the checkIDHandler have been implicitly covered in the TestServer_routes tests
// where the routing infrastructure properly sets Path Values.
func TestServer_logoutHandler(t *testing.T) {
	// create a function that matches our logout handler implementation in routes
	logoutHandler := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("WWW-Authenticate", `Basic realm="tg-spam"`)
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprintln(w, "Logged out successfully")
	}
	req := httptest.NewRequest("GET", "/logout", http.NoBody)
	w := httptest.NewRecorder()
	logoutHandler(w, req)
	resp := w.Result()
	defer resp.Body.Close()
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	assert.Equal(t, `Basic realm="tg-spam"`, resp.Header.Get("WWW-Authenticate"))
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Contains(t, string(body), "Logged out successfully")
}

// TestTemplateRendering tests that all templates render successfully with minimal settings
func TestTemplateRendering(t *testing.T) {
	tests := []struct {
		name     string
		template string
		data     any
	}{
		{
			name:     "settings.html",
			template: "settings.html",
			data: struct {
				*config.Settings
				LuaAvailablePlugins []string
				Version             string
				Database            struct {
					Type   string
					GID    string
					Status string
				}
				Backup struct {
					URL      string
					Filename string
				}
				System struct {
					Uptime string
				}
				ConfigAvailable bool
				LastUpdated     time.Time
				ConfigDBMode    bool
				BotUsername     string
				GeminiEnabled   bool
				JevEnabled      bool
			}{
				Settings: &config.Settings{
					InstanceID:          "test-instance",
					SimilarityThreshold: 0.8,
					MinMsgLen:           10,
					MaxEmoji:            5,
					MinSpamProbability:  0.7,
					MultiLangWords:      3,
					NoSpamReply:         true,
					ParanoidMode:        false,
					FirstMessagesCount:  3,
					Training:            true,
					SoftBan:             false,
					Telegram:            config.TelegramSettings{Group: "test-group"},
					Admin:               config.AdminSettings{AdminGroup: "admin-group", SuperUsers: []string{"user1", "user2"}},
					History:             config.HistorySettings{Size: 100, MinSize: 10},
					Logger:              config.LoggerSettings{Enabled: true},
					CAS:                 config.CASSettings{API: "https://api.cas.com"},
					Meta:                config.MetaSettings{LinksLimit: 3, Forward: true, Keyboard: false},
					OpenAI:              config.OpenAISettings{Token: "sk-test", Veto: true, HistorySize: 5, Model: "gpt-4o"},
					LuaPlugins:          config.LuaPluginsSettings{Enabled: true, EnabledPlugins: []string{"test.lua"}},
					AbnormalSpace:       config.AbnormalSpaceSettings{Enabled: true},
					Files:               config.FilesSettings{SamplesDataPath: "/tmp/samples", DynamicDataPath: "/tmp/dynamic", WatchInterval: 60},
					Message:             config.MessageSettings{Startup: "Hello", Spam: "Detected spam"},
					Server:              config.ServerSettings{Enabled: true, ListenAddr: ":8080"},
				},
				LuaAvailablePlugins: []string{"test.lua", "another.lua"},
				Version:             "v1.0.0",
				Database: struct {
					Type   string
					GID    string
					Status string
				}{Type: "sqlite", GID: "test-gid", Status: "Connected"},
				Backup: struct {
					URL      string
					Filename string
				}{URL: "/download/backup", Filename: "backup.sql.gz"},
				System: struct {
					Uptime string
				}{Uptime: "1h 30m"},
				ConfigAvailable: true,
				LastUpdated:     time.Now(),
				ConfigDBMode:    true,
				BotUsername:     "tg_spam_bot",
				GeminiEnabled:   true,
			},
		},
		{
			name:     "detected_spam.html",
			template: "detected_spam.html",
			data: struct {
				DetectedSpamEntries []storage.DetectedSpamInfo
				TotalDetectedSpam   int
				FilteredCount       int
				Filter              string
				OpenAIEnabled       bool
				GeminiEnabled       bool
				JevEnabled          bool
			}{
				DetectedSpamEntries: []storage.DetectedSpamInfo{
					{
						ID:        1,
						GID:       "gid1",
						Text:      "spam text",
						UserID:    123,
						UserName:  "user1",
						Timestamp: time.Now(),
						Added:     false,
						Checks:    []spamcheck.Response{{Name: "test", Spam: true, Details: "details"}},
					},
				},
				TotalDetectedSpam: 1,
				FilteredCount:     1,
				Filter:            "all",
				OpenAIEnabled:     true,
				GeminiEnabled:     false,
			},
		},
		{
			name:     "manage_samples.html",
			template: "manage_samples.html",
			data: struct {
				SpamSamples      []struct{ ID, Sample string }
				HamSamples       []struct{ ID, Sample string }
				TotalHamSamples  int
				TotalSpamSamples int
			}{
				SpamSamples: []struct{ ID, Sample string }{
					{ID: "id1", Sample: "spam sample 1"},
				},
				HamSamples: []struct{ ID, Sample string }{
					{ID: "id2", Sample: "ham sample 1"},
				},
				TotalHamSamples:  1,
				TotalSpamSamples: 1,
			},
		},
		{
			name:     "manage_users.html",
			template: "manage_users.html",
			data: struct {
				ApprovedUsers      []approved.UserInfo
				TotalApprovedUsers int
			}{
				ApprovedUsers: []approved.UserInfo{
					{UserID: "123", UserName: "user1"},
				},
				TotalApprovedUsers: 1,
			},
		},
		{
			name:     "spam_check.html",
			template: "spam_check.html",
			data: struct {
				Version string
			}{
				Version: "v1.0.0",
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			buf := new(bytes.Buffer)
			err := tmpl.ExecuteTemplate(buf, tc.template, tc.data)
			require.NoError(t, err, "template should render without errors")
			assert.NotEmpty(t, buf.String(), "template should render content")
		})
	}
}
func TestServer_SlowCheckOutlivesWriteTimeout(t *testing.T) {
	const writeTimeout, slow = 100 * time.Millisecond, 300 * time.Millisecond
	hash, err := rest.GenerateBcryptHash("test")
	require.NoError(t, err)

	srv := NewServer(Config{
		Version:  "dev",
		AuthHash: hash,
		Detector: &mocks.DetectorMock{CheckFunc: func(spamcheck.Request) (bool, []spamcheck.Response) {
			time.Sleep(slow)
			return true, []spamcheck.Response{{Name: "openai", Spam: true, Details: "slow verdict"}}
		}},
		SpamFilter: &mocks.SpamFilterMock{UpdateSpamFunc: func(string) error {
			time.Sleep(slow)
			return nil
		}},
	})
	ts := httptest.NewUnstartedServer(srv.handler())
	ts.Config.ReadTimeout, ts.Config.WriteTimeout = writeTimeout, writeTimeout
	ts.Start()
	defer ts.Close()

	post := func(t *testing.T, path, contentType, body string, htmx bool) (*http.Response, error) {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, ts.URL+path, strings.NewReader(body))
		require.NoError(t, err)
		req.Header.Set("Content-Type", contentType)
		req.SetBasicAuth("tg-spam", "test")
		if htmx {
			req.Header.Set("HX-Request", "true")
		}
		return ts.Client().Do(req)
	}

	tests := []struct {
		name, contentType, body string
		htmx                    bool
	}{
		{name: "api", contentType: "application/json", body: `{"msg":"some message","user_id":"123"}`},
		{name: "htmx form", contentType: "application/x-www-form-urlencoded", body: "msg=some+message&user_id=123", htmx: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp, err := post(t, "/check", tt.contentType, tt.body, tt.htmx)
			require.NoError(t, err)
			defer resp.Body.Close()
			assert.Equal(t, http.StatusOK, resp.StatusCode)
			body, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			assert.Contains(t, string(body), "slow verdict")
		})
	}

	t.Run("other routes keep the server timeout", func(t *testing.T) {
		resp, err := post(t, "/update/spam", "application/json", `{"msg":"some message"}`, false)
		if err == nil {
			resp.Body.Close()
		}
		require.ErrorIs(t, err, io.EOF)
	})
}

func TestServer_RunCrossOriginProtection(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srv := NewServer(Config{ListenAddr: ":9879", Version: "dev",
		Detector: &mocks.DetectorMock{
			CheckFunc: func(spamcheck.Request) (bool, []spamcheck.Response) { return false, nil },
		},
		SpamFilter: &mocks.SpamFilterMock{}})
	done := make(chan struct{})
	go func() {
		err := srv.Run(ctx)
		assert.NoError(t, err)
		close(done)
	}()
	t.Cleanup(func() { cancel(); <-done })

	require.Eventually(t, func() bool {
		resp, err := http.Get("http://localhost:9879/ping")
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	}, 2*time.Second, 50*time.Millisecond, "server did not start")

	tests := []struct {
		name          string
		method        string
		path          string
		secFetchSite  string
		origin        string
		wantForbidden bool
	}{
		{name: "GET ping allowed without headers", method: "GET", path: "/ping"},
		{name: "POST same-origin allowed", method: "POST", path: "/check", secFetchSite: "same-origin"},
		{name: "POST none allowed (direct nav)", method: "POST", path: "/check", secFetchSite: "none"},
		{name: "POST cross-site rejected", method: "POST", path: "/check",
			secFetchSite: "cross-site", wantForbidden: true},
		{name: "POST same-site rejected (subdomain)", method: "POST", path: "/check",
			secFetchSite: "same-site", wantForbidden: true},
		{name: "POST origin mismatch rejected", method: "POST", path: "/check",
			origin: "http://evil.com", wantForbidden: true},
		{name: "POST no headers (non-browser) allowed", method: "POST", path: "/check"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := bytes.NewBufferString(`{"msg":"x"}`)
			req, err := http.NewRequest(tt.method, "http://localhost:9879"+tt.path, body)
			require.NoError(t, err)
			req.Header.Set("Content-Type", "application/json")
			req.SetBasicAuth("tg-spam", "test")
			if tt.secFetchSite != "" {
				req.Header.Set("Sec-Fetch-Site", tt.secFetchSite)
			}
			if tt.origin != "" {
				req.Header.Set("Origin", tt.origin)
			}
			resp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			defer resp.Body.Close()
			if tt.wantForbidden {
				assert.Equal(t, http.StatusForbidden, resp.StatusCode, "should be rejected as cross-origin")
				return
			}
			assert.NotEqual(t, http.StatusForbidden, resp.StatusCode, "should not be rejected as cross-origin")
		})
	}
}

func TestServer_getDictionaryEntriesHandler(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		mockDict := &mocks.DictionaryMock{
			ReadFunc: func(ctx context.Context, t storage.DictionaryType) ([]string, error) {
				if t == storage.DictionaryTypeStopPhrase {
					return []string{"spam word", "bad phrase"}, nil
				}
				return []string{"ignored1", "ignored2"}, nil
			},
		}

		srv := NewServer(Config{Dictionary: mockDict})
		req := httptest.NewRequest("GET", "/dictionary", http.NoBody)
		w := httptest.NewRecorder()

		srv.getDictionaryEntriesHandler(w, req)

		resp := w.Result()
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)

		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Contains(t, string(body), "spam word")
		assert.Contains(t, string(body), "ignored1")
	})

	t.Run("error reading stop phrases", func(t *testing.T) {
		mockDict := &mocks.DictionaryMock{
			ReadFunc: func(ctx context.Context, t storage.DictionaryType) ([]string, error) {
				if t == storage.DictionaryTypeStopPhrase {
					return nil, errors.New("db error")
				}
				return []string{}, nil
			},
		}

		srv := NewServer(Config{Dictionary: mockDict})
		req := httptest.NewRequest("GET", "/dictionary", http.NoBody)
		w := httptest.NewRecorder()

		srv.getDictionaryEntriesHandler(w, req)

		resp := w.Result()
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)

		assert.Equal(t, http.StatusInternalServerError, resp.StatusCode)
		assert.Contains(t, string(body), "can't get stop phrases")
	})

	t.Run("error reading ignored words", func(t *testing.T) {
		mockDict := &mocks.DictionaryMock{
			ReadFunc: func(ctx context.Context, t storage.DictionaryType) ([]string, error) {
				if t == storage.DictionaryTypeStopPhrase {
					return []string{"spam word"}, nil
				}
				return nil, errors.New("db error")
			},
		}

		srv := NewServer(Config{Dictionary: mockDict})
		req := httptest.NewRequest("GET", "/dictionary", http.NoBody)
		w := httptest.NewRecorder()

		srv.getDictionaryEntriesHandler(w, req)

		resp := w.Result()
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)

		assert.Equal(t, http.StatusInternalServerError, resp.StatusCode)
		assert.Contains(t, string(body), "can't get ignored words")
	})
}

func TestServer_addDictionaryEntryHandler(t *testing.T) {
	t.Run("success json", func(t *testing.T) {
		mockDict := &mocks.DictionaryMock{
			AddFunc: func(ctx context.Context, t storage.DictionaryType, data string) error {
				return nil
			},
		}
		mockSpamFilter := &mocks.SpamFilterMock{
			ReloadSamplesFunc: func() error {
				return nil
			},
		}

		srv := NewServer(Config{Dictionary: mockDict, SpamFilter: mockSpamFilter})
		reqBody := `{"type": "stop_phrase", "data": "test phrase"}`
		req := httptest.NewRequest("POST", "/dictionary/add", strings.NewReader(reqBody))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()

		srv.addDictionaryEntryHandler(w, req)

		resp := w.Result()
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)

		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Contains(t, string(body), "test phrase")
		require.Len(t, mockDict.AddCalls(), 1)
		assert.Equal(t, storage.DictionaryTypeStopPhrase, mockDict.AddCalls()[0].T)
		assert.Equal(t, "test phrase", mockDict.AddCalls()[0].Data)
		assert.Len(t, mockSpamFilter.ReloadSamplesCalls(), 1)
	})

	t.Run("empty data", func(t *testing.T) {
		mockDict := &mocks.DictionaryMock{}
		srv := NewServer(Config{Dictionary: mockDict})
		reqBody := `{"type": "stop_phrase", "data": ""}`
		req := httptest.NewRequest("POST", "/dictionary/add", strings.NewReader(reqBody))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()

		srv.addDictionaryEntryHandler(w, req)

		resp := w.Result()
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)

		assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
		assert.Contains(t, string(body), "data cannot be empty")
		assert.Empty(t, mockDict.AddCalls())
	})

	t.Run("invalid type", func(t *testing.T) {
		mockDict := &mocks.DictionaryMock{}
		srv := NewServer(Config{Dictionary: mockDict})
		reqBody := `{"type": "invalid_type", "data": "test"}`
		req := httptest.NewRequest("POST", "/dictionary/add", strings.NewReader(reqBody))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()

		srv.addDictionaryEntryHandler(w, req)

		resp := w.Result()
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)

		assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
		assert.Contains(t, string(body), "invalid type")
		assert.Empty(t, mockDict.AddCalls())
	})

	t.Run("json decode error", func(t *testing.T) {
		mockDict := &mocks.DictionaryMock{}
		mockSpamFilter := &mocks.SpamFilterMock{
			ReloadSamplesFunc: func() error {
				return nil
			},
		}

		srv := NewServer(Config{Dictionary: mockDict, SpamFilter: mockSpamFilter})
		reqBody := `{"type": "stop_phrase", "data": malformed json}`
		req := httptest.NewRequest("POST", "/dictionary/add", strings.NewReader(reqBody))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()

		srv.addDictionaryEntryHandler(w, req)

		resp := w.Result()
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)

		assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
		assert.Contains(t, string(body), "can't decode request")
		assert.Empty(t, mockDict.AddCalls())
		assert.Empty(t, mockSpamFilter.ReloadSamplesCalls())
	})

	t.Run("error adding entry", func(t *testing.T) {
		mockDict := &mocks.DictionaryMock{
			AddFunc: func(ctx context.Context, t storage.DictionaryType, data string) error {
				return errors.New("database error")
			},
		}
		mockSpamFilter := &mocks.SpamFilterMock{
			ReloadSamplesFunc: func() error {
				return nil
			},
		}

		srv := NewServer(Config{Dictionary: mockDict, SpamFilter: mockSpamFilter})
		reqBody := `{"type": "stop_phrase", "data": "test phrase"}`
		req := httptest.NewRequest("POST", "/dictionary/add", strings.NewReader(reqBody))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()

		srv.addDictionaryEntryHandler(w, req)

		resp := w.Result()
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)

		assert.Equal(t, http.StatusInternalServerError, resp.StatusCode)
		assert.Contains(t, string(body), "can't add entry")
		assert.Len(t, mockDict.AddCalls(), 1)
		assert.Empty(t, mockSpamFilter.ReloadSamplesCalls()) // reload should NOT be called when add fails
	})

	t.Run("success htmx", func(t *testing.T) {
		mockDict := &mocks.DictionaryMock{
			AddFunc: func(ctx context.Context, t storage.DictionaryType, data string) error {
				return nil
			},
			ReadWithIDsFunc: func(ctx context.Context, t storage.DictionaryType) ([]storage.DictionaryEntry, error) {
				return []storage.DictionaryEntry{{ID: 1, Data: "test phrase"}}, nil
			},
		}
		mockSpamFilter := &mocks.SpamFilterMock{
			ReloadSamplesFunc: func() error {
				return nil
			},
		}

		srv := NewServer(Config{Dictionary: mockDict, SpamFilter: mockSpamFilter})
		form := url.Values{}
		form.Set("type", "stop_phrase")
		form.Set("data", "test phrase")
		req := httptest.NewRequest("POST", "/dictionary/add", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("HX-Request", "true")
		w := httptest.NewRecorder()

		srv.addDictionaryEntryHandler(w, req)

		resp := w.Result()
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)

		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Contains(t, string(body), "test phrase")
		require.Len(t, mockDict.AddCalls(), 1)
		assert.Equal(t, storage.DictionaryTypeStopPhrase, mockDict.AddCalls()[0].T)
		assert.Equal(t, "test phrase", mockDict.AddCalls()[0].Data)
		assert.Len(t, mockSpamFilter.ReloadSamplesCalls(), 1)
	})

	t.Run("empty data htmx", func(t *testing.T) {
		mockDict := &mocks.DictionaryMock{}
		srv := NewServer(Config{Dictionary: mockDict})
		form := url.Values{}
		form.Set("type", "stop_phrase")
		form.Set("data", "")
		req := httptest.NewRequest("POST", "/dictionary/add", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("HX-Request", "true")
		w := httptest.NewRecorder()

		srv.addDictionaryEntryHandler(w, req)

		resp := w.Result()
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)

		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Contains(t, string(body), "Data cannot be empty")
		assert.Equal(t, "#error-message", resp.Header.Get("HX-Retarget"))
		assert.Empty(t, mockDict.AddCalls())
	})

	t.Run("invalid type htmx", func(t *testing.T) {
		mockDict := &mocks.DictionaryMock{}
		srv := NewServer(Config{Dictionary: mockDict})
		form := url.Values{}
		form.Set("type", "invalid_type")
		form.Set("data", "test")
		req := httptest.NewRequest("POST", "/dictionary/add", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("HX-Request", "true")
		w := httptest.NewRecorder()

		srv.addDictionaryEntryHandler(w, req)

		resp := w.Result()
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)

		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Contains(t, string(body), "Invalid type")
		assert.Equal(t, "#error-message", resp.Header.Get("HX-Retarget"))
		assert.Empty(t, mockDict.AddCalls())
	})

	t.Run("reload error json", func(t *testing.T) {
		mockDict := &mocks.DictionaryMock{
			AddFunc: func(ctx context.Context, t storage.DictionaryType, data string) error {
				return nil
			},
		}
		mockSpamFilter := &mocks.SpamFilterMock{
			ReloadSamplesFunc: func() error {
				return errors.New("reload failed")
			},
		}

		srv := NewServer(Config{Dictionary: mockDict, SpamFilter: mockSpamFilter})
		reqBody := `{"type": "stop_phrase", "data": "test phrase"}`
		req := httptest.NewRequest("POST", "/dictionary/add", strings.NewReader(reqBody))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()

		srv.addDictionaryEntryHandler(w, req)

		resp := w.Result()
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)

		assert.Equal(t, http.StatusInternalServerError, resp.StatusCode)
		assert.Contains(t, string(body), "entry added but reload failed")
		assert.Len(t, mockDict.AddCalls(), 1)
		assert.Len(t, mockSpamFilter.ReloadSamplesCalls(), 1)
	})

	t.Run("reload error htmx", func(t *testing.T) {
		mockDict := &mocks.DictionaryMock{
			AddFunc: func(ctx context.Context, t storage.DictionaryType, data string) error {
				return nil
			},
			ReadWithIDsFunc: func(ctx context.Context, t storage.DictionaryType) ([]storage.DictionaryEntry, error) {
				return []storage.DictionaryEntry{{ID: 1, Data: "test phrase"}}, nil
			},
		}
		mockSpamFilter := &mocks.SpamFilterMock{
			ReloadSamplesFunc: func() error {
				return errors.New("reload failed")
			},
		}

		srv := NewServer(Config{Dictionary: mockDict, SpamFilter: mockSpamFilter})
		form := url.Values{}
		form.Set("type", "stop_phrase")
		form.Set("data", "test phrase")
		req := httptest.NewRequest("POST", "/dictionary/add", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("HX-Request", "true")
		w := httptest.NewRecorder()

		srv.addDictionaryEntryHandler(w, req)

		resp := w.Result()
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)

		// htmx continues rendering even with reload error
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Contains(t, string(body), "test phrase")
		assert.Len(t, mockDict.AddCalls(), 1)
		assert.Len(t, mockSpamFilter.ReloadSamplesCalls(), 1)
	})
}

func TestServer_deleteDictionaryEntryHandler(t *testing.T) {
	t.Run("success json", func(t *testing.T) {
		mockDict := &mocks.DictionaryMock{
			DeleteFunc: func(ctx context.Context, id int64) error {
				return nil
			},
		}
		mockSpamFilter := &mocks.SpamFilterMock{
			ReloadSamplesFunc: func() error {
				return nil
			},
		}

		srv := NewServer(Config{Dictionary: mockDict, SpamFilter: mockSpamFilter})
		reqBody := `{"id": 123}`
		req := httptest.NewRequest("POST", "/dictionary/delete", strings.NewReader(reqBody))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()

		srv.deleteDictionaryEntryHandler(w, req)

		resp := w.Result()
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)

		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Contains(t, string(body), "123")
		assert.Len(t, mockDict.DeleteCalls(), 1)
		assert.Equal(t, int64(123), mockDict.DeleteCalls()[0].ID)
		assert.Len(t, mockSpamFilter.ReloadSamplesCalls(), 1)
	})

	t.Run("error deleting", func(t *testing.T) {
		mockDict := &mocks.DictionaryMock{
			DeleteFunc: func(ctx context.Context, id int64) error {
				return errors.New("not found")
			},
		}
		mockSpamFilter := &mocks.SpamFilterMock{
			ReloadSamplesFunc: func() error {
				return nil
			},
		}

		srv := NewServer(Config{Dictionary: mockDict, SpamFilter: mockSpamFilter})
		reqBody := `{"id": 999}`
		req := httptest.NewRequest("POST", "/dictionary/delete", strings.NewReader(reqBody))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()

		srv.deleteDictionaryEntryHandler(w, req)

		resp := w.Result()
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)

		assert.Equal(t, http.StatusInternalServerError, resp.StatusCode)
		assert.Contains(t, string(body), "can't delete entry")
		assert.Empty(t, mockSpamFilter.ReloadSamplesCalls()) // reload should NOT be called when delete fails
	})

	t.Run("json decode error", func(t *testing.T) {
		mockDict := &mocks.DictionaryMock{}
		mockSpamFilter := &mocks.SpamFilterMock{
			ReloadSamplesFunc: func() error {
				return nil
			},
		}

		srv := NewServer(Config{Dictionary: mockDict, SpamFilter: mockSpamFilter})
		reqBody := `{"id": malformed json}`
		req := httptest.NewRequest("POST", "/dictionary/delete", strings.NewReader(reqBody))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()

		srv.deleteDictionaryEntryHandler(w, req)

		resp := w.Result()
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)

		assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
		assert.Contains(t, string(body), "can't decode request")
		assert.Empty(t, mockDict.DeleteCalls())
		assert.Empty(t, mockSpamFilter.ReloadSamplesCalls())
	})

	t.Run("success htmx", func(t *testing.T) {
		mockDict := &mocks.DictionaryMock{
			DeleteFunc: func(ctx context.Context, id int64) error {
				return nil
			},
			ReadWithIDsFunc: func(ctx context.Context, t storage.DictionaryType) ([]storage.DictionaryEntry, error) {
				return []storage.DictionaryEntry{{ID: 2, Data: "remaining phrase"}}, nil
			},
		}
		mockSpamFilter := &mocks.SpamFilterMock{
			ReloadSamplesFunc: func() error {
				return nil
			},
		}

		srv := NewServer(Config{Dictionary: mockDict, SpamFilter: mockSpamFilter})
		form := url.Values{}
		form.Set("id", "123")
		req := httptest.NewRequest("POST", "/dictionary/delete", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("HX-Request", "true")
		w := httptest.NewRecorder()

		srv.deleteDictionaryEntryHandler(w, req)

		resp := w.Result()
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)

		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Contains(t, string(body), "remaining phrase")
		assert.Len(t, mockDict.DeleteCalls(), 1)
		assert.Equal(t, int64(123), mockDict.DeleteCalls()[0].ID)
		assert.Len(t, mockSpamFilter.ReloadSamplesCalls(), 1)
	})

	t.Run("invalid id htmx", func(t *testing.T) {
		mockDict := &mocks.DictionaryMock{}
		srv := NewServer(Config{Dictionary: mockDict})
		form := url.Values{}
		form.Set("id", "not-a-number")
		req := httptest.NewRequest("POST", "/dictionary/delete", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("HX-Request", "true")
		w := httptest.NewRecorder()

		srv.deleteDictionaryEntryHandler(w, req)

		resp := w.Result()
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)

		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Contains(t, string(body), "Invalid ID")
		assert.Equal(t, "#error-message", resp.Header.Get("HX-Retarget"))
		assert.Empty(t, mockDict.DeleteCalls())
	})

	t.Run("reload error json", func(t *testing.T) {
		mockDict := &mocks.DictionaryMock{
			DeleteFunc: func(ctx context.Context, id int64) error {
				return nil
			},
		}
		mockSpamFilter := &mocks.SpamFilterMock{
			ReloadSamplesFunc: func() error {
				return errors.New("reload failed")
			},
		}

		srv := NewServer(Config{Dictionary: mockDict, SpamFilter: mockSpamFilter})
		reqBody := `{"id": 123}`
		req := httptest.NewRequest("POST", "/dictionary/delete", strings.NewReader(reqBody))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()

		srv.deleteDictionaryEntryHandler(w, req)

		resp := w.Result()
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)

		assert.Equal(t, http.StatusInternalServerError, resp.StatusCode)
		assert.Contains(t, string(body), "entry deleted but reload failed")
		assert.Len(t, mockDict.DeleteCalls(), 1)
		assert.Len(t, mockSpamFilter.ReloadSamplesCalls(), 1)
	})

	t.Run("reload error htmx", func(t *testing.T) {
		mockDict := &mocks.DictionaryMock{
			DeleteFunc: func(ctx context.Context, id int64) error {
				return nil
			},
			ReadWithIDsFunc: func(ctx context.Context, t storage.DictionaryType) ([]storage.DictionaryEntry, error) {
				return []storage.DictionaryEntry{{ID: 2, Data: "remaining phrase"}}, nil
			},
		}
		mockSpamFilter := &mocks.SpamFilterMock{
			ReloadSamplesFunc: func() error {
				return errors.New("reload failed")
			},
		}

		srv := NewServer(Config{Dictionary: mockDict, SpamFilter: mockSpamFilter})
		form := url.Values{}
		form.Set("id", "123")
		req := httptest.NewRequest("POST", "/dictionary/delete", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("HX-Request", "true")
		w := httptest.NewRecorder()

		srv.deleteDictionaryEntryHandler(w, req)

		resp := w.Result()
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)

		// htmx continues rendering even with reload error
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Contains(t, string(body), "remaining phrase")
		assert.Len(t, mockDict.DeleteCalls(), 1)
		assert.Len(t, mockSpamFilter.ReloadSamplesCalls(), 1)
	})
}

func TestServer_ErrorResponseContentType(t *testing.T) {
	// tests verify that error responses return correct Content-Type header (application/json)
	// this was broken when using WriteHeader() + RenderJSON() pattern

	t.Run("check handler bad request", func(t *testing.T) {
		server := NewServer(Config{})
		req := httptest.NewRequest("POST", "/check", bytes.NewBuffer([]byte("invalid json")))
		rr := httptest.NewRecorder()

		server.checkMsgHandler(rr, req)

		assert.Equal(t, http.StatusBadRequest, rr.Code)
		assert.Equal(t, "application/json; charset=utf-8", rr.Header().Get("Content-Type"))
	})

	t.Run("check id handler bad request", func(t *testing.T) {
		server := NewServer(Config{})
		req := httptest.NewRequest("GET", "/check/invalid", http.NoBody)
		req.SetPathValue("user_id", "invalid")
		rr := httptest.NewRecorder()

		server.checkIDHandler(rr, req)

		assert.Equal(t, http.StatusBadRequest, rr.Code)
		assert.Equal(t, "application/json; charset=utf-8", rr.Header().Get("Content-Type"))
	})

	t.Run("check id handler internal error", func(t *testing.T) {
		mockDetectedSpam := &mocks.DetectedSpamMock{
			FindByUserIDFunc: func(_ context.Context, _ int64) (*storage.DetectedSpamInfo, error) {
				return nil, assert.AnError
			},
		}
		server := NewServer(Config{DetectedSpam: mockDetectedSpam})
		req := httptest.NewRequest("GET", "/check/123", http.NoBody)
		req.SetPathValue("user_id", "123")
		rr := httptest.NewRecorder()

		server.checkIDHandler(rr, req)

		assert.Equal(t, http.StatusInternalServerError, rr.Code)
		assert.Equal(t, "application/json; charset=utf-8", rr.Header().Get("Content-Type"))
	})

	t.Run("update sample handler bad request", func(t *testing.T) {
		mockSpamFilter := &mocks.SpamFilterMock{
			UpdateSpamFunc: func(_ string) error { return nil },
		}
		server := NewServer(Config{SpamFilter: mockSpamFilter})
		req := httptest.NewRequest("POST", "/update/spam", bytes.NewBuffer([]byte("invalid json")))
		rr := httptest.NewRecorder()

		handler := server.updateSampleHandler(mockSpamFilter.UpdateSpam)
		handler(rr, req)

		assert.Equal(t, http.StatusBadRequest, rr.Code)
		assert.Equal(t, "application/json; charset=utf-8", rr.Header().Get("Content-Type"))
	})

	t.Run("update sample handler internal error", func(t *testing.T) {
		mockSpamFilter := &mocks.SpamFilterMock{
			UpdateSpamFunc: func(_ string) error { return assert.AnError },
		}
		server := NewServer(Config{SpamFilter: mockSpamFilter})
		reqBody, _ := json.Marshal(map[string]string{"msg": "test"})
		req := httptest.NewRequest("POST", "/update/spam", bytes.NewBuffer(reqBody))
		rr := httptest.NewRecorder()

		handler := server.updateSampleHandler(mockSpamFilter.UpdateSpam)
		handler(rr, req)

		assert.Equal(t, http.StatusInternalServerError, rr.Code)
		assert.Equal(t, "application/json; charset=utf-8", rr.Header().Get("Content-Type"))
	})

	t.Run("add dictionary entry bad request empty data", func(t *testing.T) {
		mockDict := &mocks.DictionaryMock{}
		server := NewServer(Config{Dictionary: mockDict})
		reqBody, _ := json.Marshal(map[string]string{"type": "stop_phrase", "data": ""})
		req := httptest.NewRequest("POST", "/dictionary/add", bytes.NewBuffer(reqBody))
		rr := httptest.NewRecorder()

		server.addDictionaryEntryHandler(rr, req)

		assert.Equal(t, http.StatusBadRequest, rr.Code)
		assert.Equal(t, "application/json; charset=utf-8", rr.Header().Get("Content-Type"))
	})

	t.Run("add approved user bad request no id", func(t *testing.T) {
		mockDetector := &mocks.DetectorMock{}
		mockLocator := &mocks.LocatorMock{
			UserIDByNameFunc: func(_ context.Context, _ string) int64 { return 0 },
		}
		server := NewServer(Config{Detector: mockDetector, Locator: mockLocator})
		reqBody, _ := json.Marshal(map[string]string{"user_name": ""})
		req := httptest.NewRequest("POST", "/users/add", bytes.NewBuffer(reqBody))
		rr := httptest.NewRecorder()

		handler := server.updateApprovedUsersHandler(mockDetector.AddApprovedUser)
		handler(rr, req)

		assert.Equal(t, http.StatusBadRequest, rr.Code)
		assert.Equal(t, "application/json; charset=utf-8", rr.Header().Get("Content-Type"))
	})
}

func TestDMUsers_getDMUsersHandlerJSON(t *testing.T) {
	ts := time.Date(2026, 3, 31, 10, 30, 0, 0, time.UTC)
	mockProvider := &mocks.DMUsersProviderMock{
		GetDMUsersFunc: func() []events.DMUser {
			return []events.DMUser{
				{UserID: 12345678, UserName: "dkrm", DisplayName: "Dmitry K.", Timestamp: ts},
				{UserID: 87654321, UserName: "alice", DisplayName: "Alice", Timestamp: ts.Add(-15 * time.Minute)},
			}
		},
	}

	server := NewServer(Config{DMUsersProvider: mockProvider})

	t.Run("json response", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/dm-users", http.NoBody)
		rr := httptest.NewRecorder()
		handler := http.HandlerFunc(server.getDMUsersHandler)
		handler.ServeHTTP(rr, req)

		assert.Equal(t, http.StatusOK, rr.Code)
		assert.Contains(t, rr.Header().Get("Content-Type"), "application/json")

		var result []struct {
			UserID      int64     `json:"user_id"`
			UserName    string    `json:"user_name"`
			DisplayName string    `json:"display_name"`
			Timestamp   time.Time `json:"timestamp"`
		}
		err := json.Unmarshal(rr.Body.Bytes(), &result)
		require.NoError(t, err)
		require.Len(t, result, 2)
		assert.Equal(t, int64(12345678), result[0].UserID)
		assert.Equal(t, "dkrm", result[0].UserName)
		assert.Equal(t, "Dmitry K.", result[0].DisplayName)
		assert.Equal(t, ts, result[0].Timestamp)
		assert.Equal(t, int64(87654321), result[1].UserID)
		assert.Len(t, mockProvider.GetDMUsersCalls(), 1)
	})

	t.Run("empty list", func(t *testing.T) {
		emptyProvider := &mocks.DMUsersProviderMock{
			GetDMUsersFunc: func() []events.DMUser { return nil },
		}
		srv := NewServer(Config{DMUsersProvider: emptyProvider})
		req := httptest.NewRequest("GET", "/dm-users", http.NoBody)
		rr := httptest.NewRecorder()
		http.HandlerFunc(srv.getDMUsersHandler).ServeHTTP(rr, req)

		assert.Equal(t, http.StatusOK, rr.Code)
		assert.Contains(t, rr.Body.String(), "[]")
	})

	t.Run("nil provider returns 503", func(t *testing.T) {
		srv := NewServer(Config{})
		req := httptest.NewRequest("GET", "/dm-users", http.NoBody)
		rr := httptest.NewRecorder()
		http.HandlerFunc(srv.getDMUsersHandler).ServeHTTP(rr, req)

		assert.Equal(t, http.StatusServiceUnavailable, rr.Code)
	})
}

func TestDMUsers_getDMUsersHandlerHTMX(t *testing.T) {
	mockProvider := &mocks.DMUsersProviderMock{
		GetDMUsersFunc: func() []events.DMUser {
			return []events.DMUser{
				{UserID: 12345678, UserName: "dkrm", DisplayName: "Dmitry K.", Timestamp: time.Now().Add(-2 * time.Minute)},
				{UserID: 87654321, UserName: "", DisplayName: "Alice", Timestamp: time.Now().Add(-1 * time.Hour)},
			}
		},
	}

	server := NewServer(Config{DMUsersProvider: mockProvider})
	req := httptest.NewRequest("GET", "/dm-users", http.NoBody)
	req.Header.Set("HX-Request", "true")
	rr := httptest.NewRecorder()
	http.HandlerFunc(server.getDMUsersHandler).ServeHTTP(rr, req)

	assert.Equal(t, http.StatusOK, rr.Code)
	body := rr.Body.String()
	assert.Contains(t, body, "12345678")
	assert.Contains(t, body, "Dmitry K.")
	assert.Contains(t, body, "@dkrm")
	assert.Contains(t, body, "87654321")
	assert.Contains(t, body, "Alice")
	assert.Contains(t, body, "2m ago")
	assert.Contains(t, body, "1h ago")
	assert.Contains(t, body, "copyUserID")
	assert.Len(t, mockProvider.GetDMUsersCalls(), 1)
}

func TestDMUsers_getDMUsersHandlerHTMX_Empty(t *testing.T) {
	mockProvider := &mocks.DMUsersProviderMock{
		GetDMUsersFunc: func() []events.DMUser { return nil },
	}

	server := NewServer(Config{DMUsersProvider: mockProvider})
	req := httptest.NewRequest("GET", "/dm-users", http.NoBody)
	req.Header.Set("HX-Request", "true")
	rr := httptest.NewRecorder()
	http.HandlerFunc(server.getDMUsersHandler).ServeHTTP(rr, req)

	assert.Equal(t, http.StatusOK, rr.Code)
	body := rr.Body.String()
	assert.Contains(t, body, "No recent DM users")
}

func TestDMUsers_relativeTime(t *testing.T) {
	now := time.Date(2026, 3, 31, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name string
		d    time.Duration
		want string
	}{
		{"just now", 30 * time.Second, "just now"},
		{"1 minute", 1 * time.Minute, "1m ago"},
		{"5 minutes", 5 * time.Minute, "5m ago"},
		{"1 hour", 1 * time.Hour, "1h ago"},
		{"3 hours", 3 * time.Hour, "3h ago"},
		{"1 day", 25 * time.Hour, "1d ago"},
		{"5 days", 5 * 24 * time.Hour, "5d ago"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ts := now.Add(-tc.d)
			assert.Equal(t, tc.want, relativeTime(ts, now))
		})
	}
}

func TestDMUsers_getDMUsersHandlerHTMX_ValidHTML(t *testing.T) {
	mockProvider := &mocks.DMUsersProviderMock{
		GetDMUsersFunc: func() []events.DMUser {
			return []events.DMUser{
				{UserID: 111, UserName: "bob", DisplayName: "Bob Smith", Timestamp: time.Now().Add(-5 * time.Minute)},
				{UserID: 222, UserName: "", DisplayName: "Alice", Timestamp: time.Now().Add(-2 * time.Hour)},
			}
		},
	}

	server := NewServer(Config{DMUsersProvider: mockProvider})
	req := httptest.NewRequest("GET", "/dm-users", http.NoBody)
	req.Header.Set("HX-Request", "true")
	rr := httptest.NewRecorder()
	http.HandlerFunc(server.getDMUsersHandler).ServeHTTP(rr, req)

	assert.Equal(t, http.StatusOK, rr.Code)
	body := rr.Body.String()

	// verify valid table structure
	assert.Contains(t, body, "<table")
	assert.Contains(t, body, "<thead>")
	assert.Contains(t, body, "<tbody>")
	assert.Contains(t, body, "</table>")

	// verify user data is rendered
	assert.Contains(t, body, "111")
	assert.Contains(t, body, "Bob Smith")
	assert.Contains(t, body, "@bob")
	assert.Contains(t, body, "5m ago")
	assert.Contains(t, body, "222")
	assert.Contains(t, body, "Alice")
	assert.Contains(t, body, "2h ago")

	// verify Copy ID buttons with copyUserID calls (Go templates insert spaces around integer args)
	assert.Contains(t, body, "copyUserID( 111 , this)")
	assert.Contains(t, body, "copyUserID( 222 , this)")
	assert.Contains(t, body, "Copy ID")

	// verify refresh button is present
	assert.Contains(t, body, `hx-get="/dm-users"`)
	assert.Contains(t, body, `hx-target="#dm-users-container"`)
	assert.Contains(t, body, "Refresh")
}

func TestDMUsers_settingsPageContainsDMUsersSection(t *testing.T) {
	detectorMock := &mocks.DetectorMock{
		GetLuaPluginNamesFunc: func() []string { return nil },
	}

	server := NewServer(Config{
		Version:     "1.0",
		Detector:    detectorMock,
		AppSettings: &config.Settings{Admin: config.AdminSettings{SuperUsers: []string{"admin1"}}},
	})

	rr := httptest.NewRecorder()
	req, err := http.NewRequest("GET", "/settings", http.NoBody)
	require.NoError(t, err)

	handler := http.HandlerFunc(server.htmlSettingsHandler)
	handler.ServeHTTP(rr, req)

	assert.Equal(t, http.StatusOK, rr.Code)
	body := rr.Body.String()

	// verify collapsible section exists with guide button
	assert.Contains(t, body, `id="dm-users-panel"`)
	assert.Contains(t, body, "Don't know your ID? Message the bot!")
	assert.Contains(t, body, `data-bs-toggle="collapse"`)
	assert.Contains(t, body, `data-bs-target="#dm-users-panel"`)

	// verify step-by-step instructions
	assert.Contains(t, body, "How to find your Telegram User ID")
	assert.Contains(t, body, "Open a chat with the bot")
	assert.Contains(t, body, "Send any message")
	assert.Contains(t, body, "your ID will appear in the table")

	// verify HTMX lazy-load trigger for DM users; SSE attributes are in dm_users.html,
	// loaded only when the panel is opened (not eagerly on page load)
	assert.Contains(t, body, `hx-get="/dm-users"`)
	assert.NotContains(t, body, `sse-connect="/dm-users/stream"`, "SSE should not be in settings page")

	// verify copyUserID JS function
	assert.Contains(t, body, "function copyUserID(userId, btn)")
	assert.Contains(t, body, "navigator.clipboard")
}

// pins the credential leak revmux found: the handler promises to redact service tokens and
// blanked four of five, so GET /settings returned the jev bearer token in cleartext
func TestServer_getSettingsHandler_RedactsJevToken(t *testing.T) {
	detectorMock := &mocks.DetectorMock{GetLuaPluginNamesFunc: func() []string { return nil }}
	live := &config.Settings{
		InstanceID: "test",
		Telegram:   config.TelegramSettings{Token: "tg-secret"},
		OpenAI:     config.OpenAISettings{Token: "openai-secret"},
		Gemini:     config.GeminiSettings{Token: "gemini-secret"},
		Jev:        config.JevSettings{Token: "jev-secret", Model: "jev-1.13.0"},
		Server:     config.ServerSettings{AuthHash: "$2a$bcrypt-hash"},
	}
	server := NewServer(Config{Version: "1.0", Detector: detectorMock, AppSettings: live})

	rr := httptest.NewRecorder()
	req, err := http.NewRequest("GET", "/settings", http.NoBody)
	require.NoError(t, err)
	http.HandlerFunc(server.getSettingsHandler).ServeHTTP(rr, req)
	require.Equal(t, http.StatusOK, rr.Code)

	body := rr.Body.String()
	assert.NotContains(t, body, "jev-secret", "the jev token must be redacted like every other credential")
	assert.NotContains(t, body, "tg-secret")
	assert.NotContains(t, body, "openai-secret")
	assert.NotContains(t, body, "gemini-secret")
	assert.NotContains(t, body, "$2a$bcrypt-hash")
	assert.Contains(t, body, "jev-1.13.0", "non-credential jev fields must still be visible")

	assert.Equal(t, "jev-secret", live.Jev.Token, "redaction must not mutate the live settings")
}

func TestServer_getSettingsHandler_RedactsCASToken(t *testing.T) {
	detectorMock := &mocks.DetectorMock{GetLuaPluginNamesFunc: func() []string { return nil }}
	live := &config.Settings{CAS: config.CASSettings{API: "https://api.cas.chat", Token: "cas-secret"}}
	server := NewServer(Config{Version: "1.0", Detector: detectorMock, AppSettings: live})

	rr := httptest.NewRecorder()
	req, err := http.NewRequest("GET", "/settings", http.NoBody)
	require.NoError(t, err)
	http.HandlerFunc(server.getSettingsHandler).ServeHTTP(rr, req)
	require.Equal(t, http.StatusOK, rr.Code)

	assert.NotContains(t, rr.Body.String(), "cas-secret")
	assert.Contains(t, rr.Body.String(), "https://api.cas.chat")
	assert.Equal(t, "cas-secret", live.CAS.Token, "redaction must not mutate the live settings")
}

func TestServer_htmlDetectedSpamHandler_JevFilter(t *testing.T) {
	entries := []storage.DetectedSpamInfo{
		{Text: "flagged by jev", UserName: "u1", Checks: []spamcheck.Response{{Name: "jev", Spam: true}}},
		{Text: "cleared by jev", UserName: "u2", Checks: []spamcheck.Response{
			{Name: "jev", Spam: false}, {Name: "classifier", Spam: true},
		}},
		{Text: "openai only", UserName: "u3", Checks: []spamcheck.Response{{Name: "openai", Spam: true}}},
	}
	newServer := func(jevToken string) *Server {
		return NewServer(Config{
			Version:  "1.0",
			Detector: &mocks.DetectorMock{GetLuaPluginNamesFunc: func() []string { return nil }},
			DetectedSpam: &mocks.DetectedSpamMock{
				ReadFunc: func(ctx context.Context) ([]storage.DetectedSpamInfo, error) { return entries, nil },
			},
			AppSettings: &config.Settings{Jev: config.JevSettings{Token: jevToken}},
		})
	}

	t.Run("option shows only when jev is enabled", func(t *testing.T) {
		for _, tc := range []struct {
			name, token string
			want        bool
		}{
			{"token set", "jev-secret", true},
			{"no token", "", false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				rr := httptest.NewRecorder()
				req, err := http.NewRequest("GET", "/detected_spam", http.NoBody)
				require.NoError(t, err)
				http.HandlerFunc(newServer(tc.token).htmlDetectedSpamHandler).ServeHTTP(rr, req)
				require.Equal(t, http.StatusOK, rr.Code)
				assert.Equal(t, tc.want, strings.Contains(rr.Body.String(), `value="jev"`),
					"the dropdown option must track whether jev is configured")
			})
		}
	})

	// the siblings select on a check being present, not on it having voted spam, so a message
	// jev looked at and cleared must still appear under the jev filter
	t.Run("selects entries carrying a jev check regardless of its verdict", func(t *testing.T) {
		rr := httptest.NewRecorder()
		req, err := http.NewRequest("GET", "/detected_spam?filter=jev", http.NoBody)
		require.NoError(t, err)
		http.HandlerFunc(newServer("jev-secret").htmlDetectedSpamHandler).ServeHTTP(rr, req)
		require.Equal(t, http.StatusOK, rr.Code)

		body := rr.Body.String()
		assert.Contains(t, body, "flagged by jev")
		assert.Contains(t, body, "cleared by jev")
		assert.NotContains(t, body, "openai only", "an entry with no jev check must be filtered out")
	})

	t.Run("htmx path filters the same way", func(t *testing.T) {
		rr := httptest.NewRecorder()
		req, err := http.NewRequest("GET", "/detected_spam?filter=jev", http.NoBody)
		require.NoError(t, err)
		req.Header.Set("HX-Request", "true")
		http.HandlerFunc(newServer("jev-secret").htmlDetectedSpamHandler).ServeHTTP(rr, req)
		require.Equal(t, http.StatusOK, rr.Code)

		body := rr.Body.String()
		assert.Contains(t, body, "flagged by jev")
		assert.NotContains(t, body, "openai only")
	})
}
