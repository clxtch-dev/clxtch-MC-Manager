// Copyright (c) 2026 clxtch.dev
package catalog

import (
	"context"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

const forgePromotions = "https://files.minecraftforge.net/net/minecraftforge/forge/promotions_slim.json"
const forgeMaven = "https://maven.minecraftforge.net/net/minecraftforge/forge/"
const neoMaven = "https://maven.neoforged.net/releases/net/neoforged/neoforge/"

func installerArtifact(ctx context.Context, c *http.Client, loader, game string, requested *string, java int) (Release, error) {
	version := ""
	if requested != nil {
		version = *requested
	}
	coordinate := version
	var prefix string
	switch loader {
	case "forge":
		if version == "" {
			var metadata struct{ Promos map[string]string }
			if e := JSON(ctx, c, forgePromotions, "", &metadata); e != nil {
				return Release{}, e
			}
			version = metadata.Promos[game+"-recommended"]
			if version == "" {
				version = metadata.Promos[game+"-latest"]
			}
		}
		coordinate = version
		if !strings.HasPrefix(version, game+"-") {
			coordinate = game + "-" + version
		}
		prefix = forgeMaven + url.PathEscape(coordinate) + "/forge-" + url.PathEscape(coordinate)
	case "neoforge":
		parts := strings.Split(game, ".")
		if len(parts) < 2 || len(parts) > 3 || parts[0] != "1" {
			return Release{}, errors.New("NeoForge version mapping unavailable for this Minecraft series")
		}
		patch := "0"
		if len(parts) == 3 {
			patch = parts[2]
		}
		series := parts[1] + "." + patch + "."
		if version == "" {
			response, e := get(ctx, c, neoMaven+"maven-metadata.xml", "")
			if e != nil {
				return Release{}, e
			}
			defer response.Body.Close()
			var metadata struct {
				Versions []string `xml:"versioning>versions>version"`
			}
			e = xml.NewDecoder(io.LimitReader(response.Body, 4<<20)).Decode(&metadata)
			if e != nil {
				return Release{}, e
			}
			for _, item := range slices.Backward(metadata.Versions) {
				last, ok := strings.CutPrefix(item, series)
				if _, e := strconv.Atoi(last); ok && e == nil {
					version = item
					break
				}
			}
		}
		if !strings.HasPrefix(version, series) {
			return Release{}, errors.New("NeoForge version does not match this Minecraft version")
		}
		coordinate = version
		prefix = neoMaven + url.PathEscape(coordinate) + "/neoforge-" + url.PathEscape(coordinate)
	default:
		return Release{}, errors.New("unsupported installer")
	}
	if version == "" || invalidVersion.MatchString(coordinate) {
		return Release{}, errors.New("installer version unavailable")
	}
	raw := prefix + "-installer.jar"
	response, e := get(ctx, c, raw+".sha1", "")
	if e != nil {
		return Release{}, e
	}
	defer response.Body.Close()
	body, e := io.ReadAll(io.LimitReader(response.Body, 1024))
	if e != nil {
		return Release{}, e
	}
	parts := strings.Fields(string(body))
	if len(parts) == 0 || len(parts[0]) != 40 {
		return Release{}, errors.New("installer has no valid SHA-1")
	}
	if _, e = hex.DecodeString(parts[0]); e != nil {
		return Release{}, errors.New("installer has no valid SHA-1")
	}
	return Release{URL: raw, SHA1: parts[0], Version: version, Java: java, Installer: true, Coordinate: coordinate}, nil
}

func bungee(ctx context.Context, c *http.Client, requested *string) (Release, error) {
	build := "lastSuccessfulBuild"
	if requested != nil {
		n, e := strconv.Atoi(*requested)
		if e != nil || n < 1 {
			return Release{}, errors.New("expected a BungeeCord build number")
		}
		build = *requested
	}
	root := "https://hub.spigotmc.org/jenkins/job/BungeeCord/"
	var info struct {
		Number    int
		Artifacts []struct{ FileName, RelativePath string }
	}
	if e := JSON(ctx, c, root+build+"/api/json?tree=number,artifacts[fileName,relativePath]", "", &info); e != nil {
		return Release{}, e
	}
	for _, file := range info.Artifacts {
		if file.FileName == "BungeeCord.jar" && file.RelativePath == "bootstrap/target/BungeeCord.jar" && info.Number > 0 {
			number := strconv.Itoa(info.Number)
			return Release{URL: root + number + "/artifact/" + file.RelativePath, Version: number, Java: 21}, nil
		}
	}
	return Release{}, errors.New("BungeeCord server artifact unavailable")
}
