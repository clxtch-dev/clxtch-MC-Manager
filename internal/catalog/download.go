// Copyright (c) 2026 clxtch.dev
package catalog

import (
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var invalidVersion = regexp.MustCompile(`[^A-Za-z0-9._+\-]`)
var additionalReserved = []netip.Prefix{
	netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"), netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"), netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("64:ff9b::/96"), netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("2002::/16"),
}

func IsPublicIP(address netip.Addr) bool {
	address = address.Unmap()
	if !address.IsGlobalUnicast() || address.IsPrivate() {
		return false
	}
	for _, block := range additionalReserved {
		if block.Contains(address) {
			return false
		}
	}
	return true
}

func publicURL(u *url.URL) bool {
	return u.Scheme == "https" && u.Hostname() != "" && u.User == nil && (u.Port() == "" || u.Port() == "443")
}

func NewClient() *http.Client {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = nil
	t.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, e := net.SplitHostPort(address)
		if e != nil {
			return nil, e
		}
		ips, e := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		if e != nil {
			return nil, e
		}
		if len(ips) == 0 {
			return nil, errors.New("host has no addresses")
		}
		for _, ip := range ips {
			if !IsPublicIP(ip) {
				return nil, errors.New("destination is not public")
			}
		}
		d := net.Dialer{Timeout: 10 * time.Second}
		for _, ip := range ips {
			conn, err := d.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
			if err == nil {
				return conn, nil
			}
		}
		return nil, errors.New("download connection failed")
	}
	return &http.Client{Transport: t, Timeout: 5 * time.Minute, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 || !publicURL(req.URL) {
			return errors.New("redirect denied")
		}
		if !strings.EqualFold(req.URL.Host, via[0].URL.Host) {
			req.Header.Del("x-api-key")
			req.Header.Del("Authorization")
			req.Header.Del("Referer")
		}
		return nil
	}}
}

func get(ctx context.Context, client *http.Client, raw, key string) (*http.Response, error) {
	u, e := url.Parse(raw)
	if e != nil || !publicURL(u) {
		return nil, errors.New("public HTTPS URL required")
	}
	request, e := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if e != nil {
		return nil, e
	}
	request.Header.Set("User-Agent", "clxtch-MC-Manager/phase2 (https://clxtch.dev)")
	if key != "" && u.Hostname() == "api.curseforge.com" {
		request.Header.Set("x-api-key", key)
	}
	response, e := client.Do(request)
	if e != nil {
		return nil, errors.New("upstream request failed")
	}
	if response.StatusCode != 200 {
		response.Body.Close()
		return nil, fmt.Errorf("upstream returned HTTP %d", response.StatusCode)
	}
	return response, nil
}

func JSON(ctx context.Context, client *http.Client, raw, key string, data any) error {
	r, e := get(ctx, client, raw, key)
	if e != nil {
		return e
	}
	defer r.Body.Close()
	limited := &io.LimitedReader{R: r.Body, N: 8 << 20}
	decoder := json.NewDecoder(limited)
	if e = decoder.Decode(data); e != nil {
		return e
	}
	var excess any
	if e = decoder.Decode(&excess); !errors.Is(e, io.EOF) || limited.N == 0 {
		return errors.New("invalid or oversized response")
	}
	return nil
}

type Release struct {
	URL        string
	SHA1       string
	SHA256     string
	SHA512     string
	Version    string
	Java       int
	Installer  bool
	Coordinate string
}

func Save(ctx context.Context, client *http.Client, release Release, destination string, max int64) (string, error) {
	response, e := get(ctx, client, release.URL, "")
	if e != nil {
		return "", e
	}
	defer response.Body.Close()
	if response.ContentLength > max {
		return "", errors.New("download exceeds limit")
	}
	f, e := os.CreateTemp(filepath.Dir(destination), ".download-*")
	if e != nil {
		return "", e
	}
	defer os.Remove(f.Name())
	defer f.Close()
	h1, h256, h512 := sha1.New(), sha256.New(), sha512.New()
	n, e := io.Copy(io.MultiWriter(f, h1, h256, h512), io.LimitReader(response.Body, max+1))
	if e != nil {
		return "", e
	}
	if n == 0 || n > max {
		return "", errors.New("invalid download size")
	}
	strong := hex.EncodeToString(h512.Sum(nil))
	if (release.SHA1 != "" && !strings.EqualFold(release.SHA1, hex.EncodeToString(h1.Sum(nil)))) ||
		(release.SHA256 != "" && !strings.EqualFold(release.SHA256, hex.EncodeToString(h256.Sum(nil)))) ||
		(release.SHA512 != "" && !strings.EqualFold(release.SHA512, strong)) {
		return "", errors.New("download checksum mismatch")
	}
	if e = f.Sync(); e != nil {
		return "", e
	}
	if e = f.Close(); e != nil {
		return "", e
	}
	return strong, os.Rename(f.Name(), destination)
}

const manifestURL = "https://piston-meta.mojang.com/mc/game/version_manifest_v2.json"

func Vanilla(ctx context.Context, client *http.Client, version string) (Release, error) {
	var manifest struct{ Versions []struct{ ID, URL string } }
	if e := JSON(ctx, client, manifestURL, "", &manifest); e != nil {
		return Release{}, e
	}
	for _, entry := range manifest.Versions {
		if entry.ID != version {
			continue
		}
		var detail struct {
			Downloads   map[string]struct{ URL, SHA1 string }
			JavaVersion struct{ MajorVersion int }
		}
		if e := JSON(ctx, client, entry.URL, "", &detail); e != nil {
			return Release{}, e
		}
		file := detail.Downloads["server"]
		if file.URL == "" || len(file.SHA1) != 40 {
			return Release{}, errors.New("no verified vanilla server artifact")
		}
		java := detail.JavaVersion.MajorVersion
		if java == 0 {
			java = 8
		}
		return Release{URL: file.URL, SHA1: file.SHA1, Version: version, Java: java}, nil
	}
	return Release{}, errors.New("Minecraft version is unavailable")
}

func Core(ctx context.Context, client *http.Client, loader, version string, loaderVersion *string) (Release, error) {
	if version == "" || len(version) > 64 || invalidVersion.MatchString(version) {
		return Release{}, errors.New("invalid Minecraft version")
	}
	if loaderVersion != nil && (*loaderVersion == "" || len(*loaderVersion) > 64 || invalidVersion.MatchString(*loaderVersion)) {
		return Release{}, errors.New("invalid loader version")
	}
	if loader == "velocity" {
		return paper(ctx, client, loader, version, loaderVersion, 21)
	}
	if loader == "bungeecord" {
		return bungee(ctx, client, loaderVersion)
	}
	base, e := Vanilla(ctx, client, version)
	if e != nil {
		return Release{}, e
	}
	switch loader {
	case "vanilla":
		return base, nil
	case "paper":
		return paper(ctx, client, loader, version, loaderVersion, base.Java)
	case "forge", "neoforge":
		return installerArtifact(ctx, client, loader, version, loaderVersion, base.Java)
	case "purpur":
		build := "latest"
		if loaderVersion != nil {
			build = *loaderVersion
		}
		api := "https://api.purpurmc.org/v2/purpur/" + url.PathEscape(version) + "/" + url.PathEscape(build)
		var info struct{ Build, Result string }
		if e = JSON(ctx, client, api, "", &info); e != nil {
			return Release{}, e
		}
		if info.Build == "" || invalidVersion.MatchString(info.Build) {
			return Release{}, errors.New("Purpur build unavailable")
		}
		return Release{URL: "https://api.purpurmc.org/v2/purpur/" + url.PathEscape(version) + "/" + url.PathEscape(info.Build) + "/download", Version: info.Build, Java: base.Java}, nil
	case "fabric":
		api := "https://meta.fabricmc.net/v2/versions"
		var loaders []struct {
			Loader struct {
				Version string
				Stable  bool
			}
		}
		var installers []struct {
			Version string
			Stable  bool
		}
		if e = JSON(ctx, client, api+"/loader/"+url.PathEscape(version), "", &loaders); e != nil {
			return Release{}, e
		}
		if e = JSON(ctx, client, api+"/installer", "", &installers); e != nil {
			return Release{}, e
		}
		for _, l := range loaders {
			if !(loaderVersion == nil && l.Loader.Stable || loaderVersion != nil && *loaderVersion == l.Loader.Version) {
				continue
			}
			for _, installer := range installers {
				if installer.Stable {
					return Release{URL: api + "/loader/" + url.PathEscape(version) + "/" + url.PathEscape(l.Loader.Version) + "/" + url.PathEscape(installer.Version) + "/server/jar", Version: l.Loader.Version, Java: base.Java}, nil
				}
			}
		}
		return Release{}, errors.New("Fabric loader and installer combination unavailable")
	default:
		return Release{}, errors.New("loader requires an installer-based launcher that is not enabled")
	}
}

func paper(ctx context.Context, client *http.Client, loader, version string, loaderVersion *string, java int) (Release, error) {
	var builds []struct {
		ID        int
		Channel   string
		Downloads map[string]struct {
			URL       string
			Checksums struct{ SHA256 string }
		}
	}
	target := "https://fill.papermc.io/v3/projects/" + loader + "/versions/" + url.PathEscape(version) + "/builds"
	if e := JSON(ctx, client, target, "", &builds); e != nil {
		return Release{}, e
	}
	chosen := Release{}
	highest := -1
	for _, build := range builds {
		id := strconv.Itoa(build.ID)
		if loaderVersion != nil && *loaderVersion != id || loaderVersion == nil && build.Channel != "STABLE" {
			continue
		}
		file := build.Downloads["server:default"]
		if build.ID > highest && file.URL != "" && len(file.Checksums.SHA256) == 64 {
			highest = build.ID
			chosen = Release{URL: file.URL, SHA256: file.Checksums.SHA256, Version: id, Java: java}
		}
	}
	if highest < 0 {
		return Release{}, errors.New("verified PaperMC build unavailable")
	}
	return chosen, nil
}
