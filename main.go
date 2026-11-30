package main

import (
	"context"
	"flag"
	"fmt"
	"net/http"
	"strings"

	fetchers "arken/fetchers"
	pfuncs "arken/profile_funcs"
	tagsfuncs "arken/profile_funcs/tags"

	"github.com/a-h/templ"
	"github.com/bluesky-social/indigo/atproto/atclient"
	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
)

func serveApp(store *ProfileStore, addr string) {
	fs := http.FileServer(http.Dir("./static"))
	http.Handle("/static/", http.StripPrefix("/static/", fs))

	registerAPIRoutes(store)

	http.HandleFunc("/connect", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/profile?connect=bluesky", http.StatusFound)
	})

	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			templ.Handler(homePage(store.Get())).ServeHTTP(w, r)
			return
		}
		if r.URL.Path == "/profile" {
			openBluesky := r.URL.Query().Get("connect") == "bluesky"
			templ.Handler(profilePage(store.Get(), openBluesky, false)).ServeHTTP(w, r)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/@") {
			reqHandle := CleanBlueskyInput(strings.TrimPrefix(r.URL.Path, "/@"))
			if reqHandle == "" {
				http.Redirect(w, r, "/profile", http.StatusFound)
				return
			}
			cur := store.Get()
			if strings.EqualFold(reqHandle, cur.Handle) || (cur.BlueskyConnected && cur.BlueskyHandle != "" && strings.EqualFold(reqHandle, cur.BlueskyHandle)) {
				openBluesky := r.URL.Query().Get("connect") == "bluesky"
				templ.Handler(profilePage(cur, openBluesky, false)).ServeHTTP(w, r)
				return
			}
			res, err := ResolveAndLinkBluesky(r.Context(), reqHandle, "")
			if err != nil {
				w.WriteHeader(http.StatusNotFound)
				templ.Handler(profileNotFoundPage(reqHandle, err.Error())).ServeHTTP(w, r)
				return
			}
			name := res.DisplayName
			if name == "" {
				name = res.Handle
			}
			lookedUp := ProfileData{
				Name:             name,
				Handle:           res.Handle,
				DID:              res.DID,
				Description:      res.Description,
				AvatarURL:        res.AvatarURL,
				BannerURL:        res.BannerURL,
				Bluesky:          res.BlueskyURL,
				BlueskyHandle:    res.Handle,
				BlueskyDID:       res.DID,
				BlueskyConnected: res.BlueskyURL != "",
				Tangled:          res.Tangled,
				Streamplace:      res.Streamplace,
				Pinkleap:         res.Pinkleap,
			}
			templ.Handler(profilePage(lookedUp, false, true)).ServeHTTP(w, r)
			return
		}
		http.NotFound(w, r)
	})

	fmt.Printf("arken: listening on http://localhost%s\n", addr)
	if err := http.ListenAndServe(addr, nil); err != nil {
		fmt.Printf("server error: %v\n", err)
	}
}

func main() {
	demoFlag := flag.Bool("demo", false, "run local demo preview on port 3000 without ATProto login")
	flag.Parse()

	if *demoFlag {
		store := NewProfileStore(ProfileData{
			Name:             "Arken",
			Handle:           "arken.fun",
			Description:      "AT Protocol link hub & personal page for the decentralized web.",
			AvatarURL:        "",
			Bluesky:          "",
			BlueskyConnected: false,
			Tangled:          "https://tangled.sh",
			Streamplace:      "@arken.zone",
			Pinkleap:         "https://pinkleap.com",
			Tags:             []string{"atproto", "bluesky", "golang", "decentralized", "hub"},
		})
		serveApp(store, ":3000")
		return
	}

	ctx := context.Background()

	var handle string
	var password string
	var description string
	var tag1, tag2, tag3, tag4, tag5 string
	var command string

	fmt.Scan(&handle)
	fmt.Scan(&password)

	client, _ := atclient.LoginWithPassword(ctx,
		identity.DefaultDirectory(),
		syntax.AtIdentifier(handle),
		password,
		"",
		nil,
	)

	did := fmt.Sprintf("%s", client.AccountDID)
	fmt.Printf("ok! %s\n", did)

	profile := pfuncs.FetchProfile(client, did)

	if profile != true {
		fmt.Scan(&description)
		pfuncs.WriteDescription(ctx, description, handle, did, client)
	}

	tags, tags_rec := tagsfuncs.FetchTags(client, did)
	tags_check := tagsfuncs.CheckTags(tags_rec)

	if tags != true || tags_check == true {
		tagNum := []*string{&tag1, &tag2, &tag3, &tag4, &tag5}
		tagDesc := []string{"main", "hobby", "first fandom", "second fandom", "minor activity"}

		for i := 0; i < 5; i++ {
			fmt.Printf("Enter your %s tag:", tagDesc[i])
			fmt.Scan(tagNum[i])
		}
		switch {
		case tags != true:
			tagsfuncs.WriteTags(ctx, did, client, tag1, tag2, tag3, tag4, tag5, false)
		case tags_check == true:
			tagsfuncs.WriteTags(ctx, did, client, tag1, tag2, tag3, tag4, tag5, true)
		}

	}

	profileData := pfuncs.ParseDesc(pfuncs.GetDescription(did, client, ctx))
	fmt.Println(profileData)

	avatar := pfuncs.FetchAvatar(did, client, ctx)
	fmt.Println(avatar)

	tangledProfile := strings.TrimSpace(fetchers.FetchTangled(handle, client, did))
	if tangledProfile != "" {
		fmt.Printf("Tangled profile: %s\n", tangledProfile)
	}
	blueskyProfile := strings.TrimSpace(fetchers.FetchBluesky(handle, client, did))
	if blueskyProfile != "" {
		fmt.Printf("Bluesky profile: %s\n", blueskyProfile)
	}
	pinkleapProfile := strings.TrimSpace(fetchers.FetchPinkleap(handle, client, did))
	if pinkleapProfile != "" {
		fmt.Printf("Pinkleap profile: %s\n", pinkleapProfile)
	}
	streamplaceProfile := strings.TrimSpace(fetchers.FetchStreamplace(handle, client, did))
	if streamplaceProfile != "" {
		fmt.Printf("Streamplace profile: %s\n", streamplaceProfile)
	}

	avatarURL := ""
	if avatar != "" {
		avatarURL = fmt.Sprintf("https://cdn.bsky.app/img/avatar/plain/%s/%s@jpeg", did, avatar)
	}

	store := NewProfileStore(ProfileData{
		Name:             handle,
		Handle:           handle,
		DID:              did,
		Description:      profileData,
		AvatarURL:        avatarURL,
		Bluesky:          blueskyProfile,
		BlueskyHandle:    handle,
		BlueskyDID:       did,
		BlueskyConnected: blueskyProfile != "",
		Tangled:          tangledProfile,
		Streamplace:      streamplaceProfile,
		Pinkleap:         pinkleapProfile,
		Tags:             []string{tag1, tag2, tag3, tag4, tag5},
	})

	serveApp(store, ":3000")

	fmt.Scan(&command)
}
