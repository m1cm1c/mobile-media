package internal

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

const sqliteCommand = "sqlite3"
const findmntCommand = "findmnt"
const digikamDBName = "digikam4.db"

type catalogMetadata struct {
	Date      string
	Tags      []catalogTag
	Title     string
	Caption   string
	Rating    *int
	Latitude  *float64
	Longitude *float64
	Altitude  *float64
}

type catalogTag struct {
	Name string
	Path string
}

// A single SELECT gives the planner and renderer the same catalog snapshot.
const catalogQuery = `
WITH RECURSIVE tag_paths(id, name, path) AS (
    SELECT id, name, name FROM Tags WHERE id > 0 AND pid = 0
    UNION ALL
    SELECT t.id, t.name, p.path || '/' || t.name
    FROM Tags t JOIN tag_paths p ON t.pid = p.id WHERE t.id > 0
)
SELECT json_group_array(json_object(
    'RootID', r.id, 'Identifier', r.identifier, 'Root', r.specificPath, 'Album', a.relativePath, 'Name', i.name,
    'Date', info.creationDate, 'Rating', info.rating,
    'Title', (SELECT comment FROM ImageComments WHERE imageid = i.id AND type = 3
              AND language = 'x-default' ORDER BY id DESC LIMIT 1),
    'Caption', (SELECT comment FROM ImageComments WHERE imageid = i.id AND type = 1
                AND language = 'x-default' AND coalesce(author, '') = '' ORDER BY id DESC LIMIT 1),
    'Latitude', pos.latitudeNumber, 'Longitude', pos.longitudeNumber, 'Altitude', pos.altitude,
    'Tags', json((SELECT json_group_array(json_object('Name', name, 'Path', path)) FROM (
        SELECT DISTINCT t.name, t.path FROM ImageTags it JOIN tag_paths t ON it.tagid = t.id
        WHERE it.imageid = i.id AND NOT EXISTS (
            SELECT 1 FROM TagProperties tp WHERE tp.tagid = t.id AND tp.property = 'internalTag'
        )
        ORDER BY t.path
    )))
))
FROM Images i
JOIN Albums a ON i.album = a.id
JOIN AlbumRoots r ON a.albumRoot = r.id
LEFT JOIN ImageInformation info ON info.imageid = i.id
LEFT JOIN ImagePositions pos ON pos.imageid = i.id
WHERE i.status = 1 AND i.category IN (1, 2);
`

func readCatalog(ctx context.Context, database, source string) (map[string]catalogMetadata, error) {
	database, err := filepath.Abs(database)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, metadataTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, sqliteCommand, "-init", "/dev/null", "-batch", "-bail", "-readonly",
		"-cmd", ".timeout 5000", database, catalogQuery)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	output, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("read digiKam catalog %q: %w %s", database, err, strings.TrimSpace(stderr.String()))
	}
	var rows []struct {
		RootID                        int
		Identifier, Root, Album, Name string
		catalogMetadata
	}
	if err := json.Unmarshal(output, &rows); err != nil {
		return nil, fmt.Errorf("decode digiKam catalog %q: %w", database, err)
	}

	var mounts struct{ Filesystems []catalogMount }
	mountOutput, err := exec.CommandContext(ctx, findmntCommand, "--json", "--list", "--uniq",
		"--output", "TARGET,UUID,LABEL,MAJ:MIN").Output()
	if err != nil {
		return nil, fmt.Errorf("list mounted filesystems for digiKam: %w", err)
	}
	if err := json.Unmarshal(mountOutput, &mounts); err != nil {
		return nil, fmt.Errorf("decode mounted filesystems: %w", err)
	}

	slices.SortFunc(mounts.Filesystems, func(a, b catalogMount) int {
		return len(b.Target) - len(a.Target)
	})
	catalog := make(map[string]catalogMetadata)
	roots := make(map[int]catalogRoot)
	for _, row := range rows {
		root, resolved := roots[row.RootID]
		if !resolved {
			root, err = resolveCatalogRoot(row.Identifier, row.Root, source, mounts.Filesystems)
			if err != nil {
				return nil, fmt.Errorf("resolve digiKam collection root %d: %w", row.RootID, err)
			}
			roots[row.RootID] = root
		}
		album := strings.TrimPrefix(row.Album, "/")
		if root.path == "" || !filepath.IsLocal(filepath.Clean(album)) ||
			!filepath.IsLocal(row.Name) || row.Name == "." || filepath.Base(row.Name) != row.Name {
			continue
		}
		path := filepath.Join(root.path, album, row.Name)
		if !withinDirectory(source, path) || !root.mount.sameVolume(mountForPath(path, mounts.Filesystems)) {
			continue
		}
		if _, exists := catalog[path]; exists {
			return nil, fmt.Errorf("duplicate digiKam catalog entries for %q", path)
		}
		catalog[path] = row.catalogMetadata
	}
	return catalog, nil
}

type catalogMount struct {
	Target, UUID, Label string
	Device              string `json:"maj:min"`
}

type catalogRoot struct {
	path  string
	mount catalogMount
}

func mountForPath(path string, mounts []catalogMount) catalogMount {
	for _, mount := range mounts {
		if filepath.IsAbs(mount.Target) && withinDirectory(mount.Target, path) {
			return mount
		}
	}
	return catalogMount{}
}

func (mount catalogMount) sameVolume(other catalogMount) bool {
	return mount.Target != "" && other.Target != "" &&
		(mount.Target == other.Target || mount.Device != "" && mount.Device == other.Device)
}

func resolveCatalogRoot(identifier, specificPath, source string, mounts []catalogMount) (catalogRoot, error) {
	volume, err := url.Parse(identifier)
	if err != nil || volume.Scheme != "volumeid" {
		return catalogRoot{}, nil
	}
	query, err := url.ParseQuery(strings.ReplaceAll(volume.RawQuery, "+", "%2B"))
	if err != nil {
		return catalogRoot{}, err
	}
	uuid, label, mountPath := query.Get("uuid"), query.Get("label"), query.Get("mountpath")
	fileUUID := query.Get("fileuuid")
	if path := query.Get("path"); uuid == "" && label == "" && mountPath == "" && filepath.IsAbs(path) {
		root, err := filepath.EvalSymlinks(path)
		if errors.Is(err, fs.ErrNotExist) {
			return catalogRoot{}, nil
		}
		if err != nil {
			return catalogRoot{}, err
		}
		if fileUUID != "" && !matchesCatalogUUID(root, fileUUID) {
			return catalogRoot{}, nil
		}
		return catalogRoot{root, mountForPath(root, mounts)}, nil
	}
	relative := filepath.Clean(strings.TrimPrefix(specificPath, "/"))
	if !strings.HasPrefix(specificPath, "/") || !filepath.IsLocal(relative) {
		return catalogRoot{}, nil
	}

	var root catalogRoot
	labelMatches := 0
	for _, mount := range mounts {
		if !filepath.IsAbs(mount.Target) {
			continue
		}
		switch {
		case uuid != "":
			if !strings.EqualFold(mount.UUID, uuid) {
				continue
			}
		case label != "":
			if mount.Label != label || query.Has("directoryhash") {
				continue
			}
			labelMatches++
		case mountPath != "":
			if mount.Target != filepath.Clean(mountPath) {
				continue
			}
		default:
			continue
		}
		candidate, err := filepath.EvalSymlinks(filepath.Join(mount.Target, relative))
		if err != nil || !withinDirectory(candidate, source) && !withinDirectory(source, candidate) {
			continue
		}
		serving := mountForPath(candidate, mounts)
		if !mount.sameVolume(serving) && !matchesCatalogUUID(candidate, fileUUID) {
			continue
		}
		if root.path != "" && candidate != root.path {
			return catalogRoot{}, fmt.Errorf("volume matches both %q and %q", root.path, candidate)
		}
		root = catalogRoot{candidate, serving}
	}
	if root.path != "" && labelMatches > 1 {
		return catalogRoot{}, fmt.Errorf("volume label %q matches multiple mounts", label)
	}
	return root, nil
}

// digiKam's collection UUID identifies a root reached through a different volume.
func matchesCatalogUUID(root, uuid string) bool {
	if uuid == "" {
		return false
	}
	path := filepath.Join(root, ".dtrash", "digikam.uuid")
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > int64(len(uuid)+2) {
		return false
	}
	data, err := os.ReadFile(path)
	return err == nil && strings.EqualFold(strings.TrimSpace(string(data)), uuid)
}
