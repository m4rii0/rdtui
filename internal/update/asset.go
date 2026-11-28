package update

import (
	_ "embed"
	"fmt"
	"runtime"
	"strings"
)

// GOOS, GOARCH, and binary filename suffix, also read by make build-all.
//
//go:embed targets.txt
var releaseTargets string

type Platform struct {
	OS   string
	Arch string
}

func CurrentPlatform() Platform {
	return Platform{OS: runtime.GOOS, Arch: runtime.GOARCH}
}

func (p Platform) normalize() Platform {
	if p.OS == "" {
		p.OS = runtime.GOOS
	}
	if p.Arch == "" {
		p.Arch = runtime.GOARCH
	}
	return p
}

func (p Platform) AssetName() (string, error) {
	p = p.normalize()
	for line := range strings.Lines(releaseTargets) {
		fields := strings.Fields(line)
		if len(fields) == 3 && fields[0] == p.OS && fields[1] == p.Arch {
			return "rdtui-" + fields[2], nil
		}
	}
	return "", fmt.Errorf("self-update is unsupported for %s/%s", p.OS, p.Arch)
}

func SelectAsset(release Release, platform Platform) (Asset, string, error) {
	assetName, err := platform.AssetName()
	if err != nil {
		return Asset{}, "", err
	}
	asset, ok := AssetByName(release, assetName)
	if !ok {
		return Asset{}, assetName, fmt.Errorf("release %s does not contain expected asset %q", release.TagName, assetName)
	}
	if asset.BrowserDownloadURL == "" {
		return Asset{}, assetName, fmt.Errorf("release asset %q has no download URL", assetName)
	}
	return asset, assetName, nil
}

func AssetByName(release Release, name string) (Asset, bool) {
	for _, asset := range release.Assets {
		if asset.Name == name {
			return asset, true
		}
	}
	return Asset{}, false
}
