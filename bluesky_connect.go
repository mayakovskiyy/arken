package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	fetchers "arken/fetchers"

	"github.com/bluesky-social/indigo/api/agnostic"
	"github.com/bluesky-social/indigo/atproto/atclient"
	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
)

// ProfileStore holds the active profile state safely across concurrent HTTP requests.
type ProfileStore struct {
	mu      sync.RWMutex
	initial ProfileData
	profile ProfileData
}

func NewProfileStore(initial ProfileData) *ProfileStore {
	norm := normalizeProfile(initial)
	return &ProfileStore{initial: norm, profile: norm}
}

func (s *ProfileStore) Get() ProfileData {
	s.mu.RLock()
	defer s.mu.RUnlock()
	cp := s.profile
	if s.profile.Tags != nil {
		cp.Tags = append([]string(nil), s.profile.Tags...)
	}
	return cp
}

func (s *ProfileStore) Update(fn func(*ProfileData)) ProfileData {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(&s.profile)
	s.profile = normalizeProfile(s.profile)
	cp := s.profile
	if s.profile.Tags != nil {
		cp.Tags = append([]string(nil), s.profile.Tags...)
	}
	return cp
}

func normalizeProfile(p ProfileData) ProfileData {
	p.Name = strings.TrimSpace(p.Name)
	p.Handle = strings.TrimSpace(strings.TrimPrefix(p.Handle, "@"))
	p.Bluesky = strings.TrimSpace(p.Bluesky)
	p.BlueskyHandle = strings.TrimSpace(strings.TrimPrefix(p.BlueskyHandle, "@"))
	p.Tangled = strings.TrimSpace(p.Tangled)
	p.Streamplace = strings.TrimSpace(p.Streamplace)
	p.Pinkleap = strings.TrimSpace(p.Pinkleap)
	if p.Bluesky != "" && !p.BlueskyConnected {
		p.BlueskyConnected = true
	}
	return p
}

type bskyPublicProfile struct {
	DID         string `json:"did"`
	Handle      string `json:"handle"`
	DisplayName string `json:"displayName"`
	Description string `json:"description"`
	Avatar      string `json:"avatar"`
	Banner      string `json:"banner"`
	Error       string `json:"error"`
	Message     string `json:"message"`
}

// BlueskyLinkResult holds verified ATProto / Bluesky account data returned after linking.
type BlueskyLinkResult struct {
	DID         string
	Handle      string
	DisplayName string
	Description string
	AvatarURL   string
	BannerURL   string
	BlueskyURL  string
	Tangled     string
	Streamplace string
	Pinkleap    string
}

// CleanBlueskyInput normalizes a user-entered Bluesky handle, profile URL, or DID.
func CleanBlueskyInput(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "@")
	for _, prefix := range []string{
		"https://bsky.app/profile/",
		"http://bsky.app/profile/",
		"bsky.app/profile/",
	} {
		if strings.HasPrefix(strings.ToLower(s), prefix) {
			s = s[len(prefix):]
			break
		}
	}
	s = strings.Trim(s, "/")
	s = strings.TrimPrefix(s, "@")
	return strings.TrimSpace(s)
}

// ResolveAndLinkBluesky verifies an ATProto/Bluesky account (publicly via AppView/DID,
// or with an App Password when provided) and returns profile metadata & linked services.
func ResolveAndLinkBluesky(ctx context.Context, rawHandle string, appPassword string) (*BlueskyLinkResult, error) {
	actor := CleanBlueskyInput(rawHandle)
	if actor == "" {
		return nil, errors.New("Enter a Bluesky handle (for example, alice.bsky.social).")
	}

	atid, err := syntax.ParseAtIdentifier(actor)
	if err != nil {
		return nil, fmt.Errorf("“%s” is not a valid Bluesky handle or DID. Use a full handle like alice.bsky.social.", actor)
	}

	res := &BlueskyLinkResult{
		Handle: actor,
	}

	var authedClient *atclient.APIClient
	if strings.TrimSpace(appPassword) != "" {
		loginCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		c, loginErr := atclient.LoginWithPassword(loginCtx, identity.DefaultDirectory(), atid, strings.TrimSpace(appPassword), "", nil)
		if loginErr != nil {
			return nil, fmt.Errorf("Bluesky authentication failed: %v", loginErr)
		}
		authedClient = c
		if c.AccountDID != nil && *c.AccountDID != "" {
			res.DID = string(*c.AccountDID)
		}
	}

	// Fetch public profile metadata from Bluesky AppView.
	pub, pubErr := fetchPublicBlueskyProfile(ctx, actor)
	if pubErr == nil {
		res.DID = pub.DID
		if pub.Handle != "" {
			res.Handle = pub.Handle
		}
		res.DisplayName = strings.TrimSpace(pub.DisplayName)
		res.Description = strings.TrimSpace(pub.Description)
		res.AvatarURL = strings.TrimSpace(pub.Avatar)
		res.BannerURL = strings.TrimSpace(pub.Banner)
	} else if authedClient == nil {
		// Fall back to direct ATProto identity resolution in case the handle is on a custom PDS.
		lookupCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
		defer cancel()
		ident, idErr := identity.DefaultDirectory().Lookup(lookupCtx, atid)
		if idErr != nil {
			return nil, pubErr
		}
		res.DID = string(ident.DID)
		if ident.Handle != "" && ident.Handle != "handle.invalid" {
			res.Handle = string(ident.Handle)
		}
	}

	if res.Handle != "" {
		res.BlueskyURL = "https://bsky.app/profile/" + res.Handle
	} else if res.DID != "" {
		res.BlueskyURL = "https://bsky.app/profile/" + res.DID
	}

	// Check auxiliary ATProto records (Tangled, Pinkleap, Streamplace) if we have a DID.
	if res.DID != "" {
		var lexClient *atclient.APIClient
		if authedClient != nil {
			lexClient = authedClient
		} else {
			lookupCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
			ident, idErr := identity.DefaultDirectory().LookupDID(lookupCtx, syntax.DID(res.DID))
			cancel()
			if idErr == nil && ident != nil && ident.PDSEndpoint() != "" {
				lexClient = atclient.NewAPIClient(ident.PDSEndpoint())
			}
		}

		if lexClient != nil {
			if res.DisplayName == "" && res.AvatarURL == "" {
				fillProfileFromPDS(ctx, lexClient, res)
			}
			if t := strings.TrimSpace(fetchers.FetchTangled(res.Handle, lexClient, res.DID)); t != "" {
				res.Tangled = t
			}
			if p := strings.TrimSpace(fetchers.FetchPinkleap(res.Handle, lexClient, res.DID)); p != "" {
				res.Pinkleap = p
			}
			if sp := strings.TrimSpace(fetchers.FetchStreamplace(res.Handle, lexClient, res.DID)); sp != "" {
				res.Streamplace = sp
			}
		}
	}

	return res, nil
}

func fillProfileFromPDS(ctx context.Context, c *atclient.APIClient, res *BlueskyLinkResult) {
	pdsCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	ans, err := agnostic.RepoGetRecord(pdsCtx, c, "", "app.bsky.actor.profile", res.DID, "self")
	if err != nil || ans == nil || ans.Value == nil {
		return
	}
	raw, err := json.Marshal(ans.Value)
	if err != nil {
		return
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return
	}
	if dn, ok := m["displayName"].(string); ok && res.DisplayName == "" {
		res.DisplayName = strings.TrimSpace(dn)
	}
	if desc, ok := m["description"].(string); ok && res.Description == "" {
		res.Description = strings.TrimSpace(desc)
	}
	if av, ok := m["avatar"].(map[string]any); ok && res.AvatarURL == "" {
		if ref, ok := av["ref"].(map[string]any); ok {
			if link, ok := ref["$link"].(string); ok && link != "" {
				res.AvatarURL = fmt.Sprintf("https://cdn.bsky.app/img/avatar/plain/%s/%s@jpeg", res.DID, link)
			}
		}
	}
	if bn, ok := m["banner"].(map[string]any); ok && res.BannerURL == "" {
		if ref, ok := bn["ref"].(map[string]any); ok {
			if link, ok := ref["$link"].(string); ok && link != "" {
				res.BannerURL = fmt.Sprintf("https://cdn.bsky.app/img/banner/plain/%s/%s@jpeg", res.DID, link)
			}
		}
	}
}

func fetchPublicBlueskyProfile(ctx context.Context, actor string) (*bskyPublicProfile, error) {
	reqCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()

	endpoint := "https://public.api.bsky.app/xrpc/app.bsky.actor.getProfile?actor=" + url.QueryEscape(actor)
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("Could not reach Bluesky directory: %v", err)
	}
	defer resp.Body.Close()

	var out bskyPublicProfile
	if decErr := json.NewDecoder(resp.Body).Decode(&out); decErr != nil {
		return nil, fmt.Errorf("Unexpected response from Bluesky API (HTTP %d).", resp.StatusCode)
	}

	if resp.StatusCode != http.StatusOK || out.Error != "" {
		msg := out.Message
		if msg == "" {
			msg = fmt.Sprintf("Account “%s” was not found on Bluesky.", actor)
		}
		return nil, errors.New(msg)
	}

	if out.DID == "" {
		return nil, fmt.Errorf("Account “%s” was not found on Bluesky.", actor)
	}
	return &out, nil
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func registerAPIRoutes(store *ProfileStore) {
	http.HandleFunc("/api/connect/bluesky", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "Method not allowed."})
			return
		}

		var body struct {
			Handle      string `json:"handle"`
			AppPassword string `json:"appPassword"`
			SyncProfile bool   `json:"syncProfile"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "Invalid JSON request body."})
			return
		}

		res, err := ResolveAndLinkBluesky(r.Context(), body.Handle, body.AppPassword)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}

		updated := store.Update(func(p *ProfileData) {
			p.BlueskyConnected = true
			p.BlueskyHandle = res.Handle
			p.BlueskyDID = res.DID
			p.Bluesky = res.BlueskyURL
			if res.DID != "" {
				p.DID = res.DID
			}
			if body.SyncProfile {
				if res.DisplayName != "" {
					p.Name = res.DisplayName
				} else if res.Handle != "" {
					p.Name = res.Handle
				}
				if res.Handle != "" {
					p.Handle = res.Handle
				}
				if res.Description != "" {
					p.Description = res.Description
				}
				if res.AvatarURL != "" {
					p.AvatarURL = res.AvatarURL
				}
				if res.BannerURL != "" {
					p.BannerURL = res.BannerURL
				}
			}
			if res.Tangled != "" {
				p.Tangled = res.Tangled
			}
			if res.Streamplace != "" {
				p.Streamplace = res.Streamplace
			}
			if res.Pinkleap != "" {
				p.Pinkleap = res.Pinkleap
			}
		})

		writeJSON(w, http.StatusOK, map[string]any{
			"ok":      true,
			"profile": updated,
		})
	})

	http.HandleFunc("/api/disconnect/bluesky", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "Method not allowed."})
			return
		}

		updated := store.Update(func(p *ProfileData) {
			oldBsky := p.BlueskyHandle
			p.BlueskyConnected = false
			p.Bluesky = ""
			p.BlueskyHandle = ""
			p.BlueskyDID = ""
			if oldBsky != "" && strings.EqualFold(p.Handle, oldBsky) {
				p.Handle = store.initial.Handle
				p.Name = store.initial.Name
				p.Description = store.initial.Description
				p.AvatarURL = store.initial.AvatarURL
				p.BannerURL = store.initial.BannerURL
				p.DID = store.initial.DID
			}
		})

		writeJSON(w, http.StatusOK, map[string]any{
			"ok":      true,
			"profile": updated,
		})
	})

	http.HandleFunc("/api/profile/update", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "Method not allowed."})
			return
		}

		var body struct {
			Name        string   `json:"name"`
			Description string   `json:"description"`
			Tags        []string `json:"tags"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "Invalid JSON request body."})
			return
		}

		name := strings.TrimSpace(body.Name)
		if name == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "Display name cannot be empty."})
			return
		}

		var cleanTags []string
		for _, t := range body.Tags {
			trimmed := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(t), "#"))
			if trimmed != "" {
				cleanTags = append(cleanTags, trimmed)
			}
		}

		updated := store.Update(func(p *ProfileData) {
			p.Name = name
			p.Description = strings.TrimSpace(body.Description)
			p.Tags = cleanTags
		})

		writeJSON(w, http.StatusOK, map[string]any{
			"ok":      true,
			"profile": updated,
		})
	})
}
