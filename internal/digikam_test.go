package internal

import (
	"context"
	"encoding/json"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func catalogFixture(t *testing.T, root string) string {
	t.Helper()
	if _, err := exec.LookPath(sqliteCommand); err != nil {
		t.Skipf("catalog fixture requires %s: %v", sqliteCommand, err)
	}
	database := filepath.Join(t.TempDir(), digikamDBName)
	catalogSQL(t, database, `
CREATE TABLE AlbumRoots (id INTEGER, identifier TEXT, specificPath TEXT);
CREATE TABLE Albums (id INTEGER, albumRoot INTEGER, relativePath TEXT);
CREATE TABLE Images (id INTEGER, album INTEGER, name TEXT, status INTEGER, category INTEGER);
CREATE TABLE ImageInformation (imageid INTEGER, creationDate TEXT, rating INTEGER);
CREATE TABLE ImageComments (id INTEGER PRIMARY KEY, imageid INTEGER, type INTEGER, language TEXT, author TEXT, comment TEXT);
CREATE TABLE ImagePositions (imageid INTEGER, latitudeNumber REAL, longitudeNumber REAL, altitude REAL);
CREATE TABLE ImageTags (imageid INTEGER, tagid INTEGER);
CREATE TABLE Tags (id INTEGER, pid INTEGER, name TEXT);
CREATE TABLE TagProperties (tagid INTEGER, property TEXT);
INSERT INTO AlbumRoots VALUES (1, 'volumeid:?path=`+url.PathEscape(root)+`', '/');
INSERT INTO Albums VALUES (1, 1, '/'), (2, 1, '/album');
`)
	return database
}

func catalogSQL(t *testing.T, database, query string) {
	t.Helper()
	output, err := exec.Command(sqliteCommand, "-init", "/dev/null", "-batch", "-bail", database, query).CombinedOutput()
	if err != nil {
		t.Fatalf("write fixture catalog: %s %v", output, err)
	}
}

func TestCatalogSeparatesVolumesWithSameCollectionPath(t *testing.T) {
	system, removable := t.TempDir(), t.TempDir()
	database := catalogFixture(t, system)
	catalogSQL(t, database, `
UPDATE AlbumRoots SET identifier = 'volumeid:?uuid=SYSTEM', specificPath = '/Photos';
INSERT INTO AlbumRoots VALUES (2, 'volumeid:?uuid=REMOVABLE', '/Photos'),
                              (3, 'volumeid:?uuid=OFFLINE', '/Photos');
INSERT INTO Albums VALUES (3, 2, '/album'), (4, 3, '/album');
INSERT INTO Images VALUES (1, 2, 'same.jpg', 1, 1), (2, 3, 'same.jpg', 1, 1),
                           (3, 4, 'offline.jpg', 1, 1);
INSERT INTO ImageInformation VALUES (1, '2020-02-01', 1), (2, '2020-02-02', 2),
                                    (3, '2020-02-03', 3);
`)
	stubCatalogMounts(t, []catalogMount{
		{Target: system, UUID: "system"}, {Target: removable, UUID: "removable"},
	})
	for mount, want := range map[string]string{system: "2020-02-01", removable: "2020-02-02"} {
		source := filepath.Join(mount, "Photos")
		if err := os.Mkdir(source, 0700); err != nil {
			t.Fatal(err)
		}
		catalog, err := readCatalog(context.Background(), database, source)
		if err != nil {
			t.Fatal(err)
		}
		if got := catalog[filepath.Join(source, "album", "same.jpg")].Date; len(catalog) != 1 || got != want {
			t.Fatalf("resolve %s: got %d entries and date %q, want one entry dated %q", source, len(catalog), got, want)
		}
	}
}

func stubCatalogMounts(t *testing.T, filesystems []catalogMount) {
	t.Helper()
	bin := t.TempDir()
	mounts, err := json.Marshal(struct{ Filesystems []catalogMount }{filesystems})
	if err != nil {
		t.Fatal(err)
	}
	stub := "#!/bin/sh\ncat <<'JSON'\n" + string(mounts) + "\nJSON\n"
	if err := os.WriteFile(filepath.Join(bin, findmntCommand), []byte(stub), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestCatalogRejectsHiddenVolume(t *testing.T) {
	for _, mountAt := range []string{"Photos", "Photos/album"} {
		t.Run(mountAt, func(t *testing.T) {
			system := t.TempDir()
			source := filepath.Join(system, "Photos")
			removable := filepath.Join(system, mountAt)
			if err := os.MkdirAll(filepath.Join(source, "album"), 0700); err != nil {
				t.Fatal(err)
			}
			database := catalogFixture(t, source)
			album := "/"
			if mountAt == "Photos" {
				album = "/album"
			}
			catalogSQL(t, database, `
UPDATE AlbumRoots SET identifier = 'volumeid:?uuid=system', specificPath = '/Photos';
INSERT INTO AlbumRoots VALUES (2, 'volumeid:?uuid=removable', '/');
INSERT INTO Albums VALUES (3, 2, '`+album+`');
INSERT INTO Images VALUES (1, 2, 'same.jpg', 1, 1), (2, 3, 'same.jpg', 1, 1),
                           (3, 2, 'hidden-only.jpg', 1, 1);
INSERT INTO ImageInformation VALUES (1, '2020-02-01', 1), (2, '2020-02-02', 2),
                                    (3, '2020-02-03', 3);
`)
			stubCatalogMounts(t, []catalogMount{
				{Target: system, UUID: "system", Device: "8:1"},
				{Target: removable, UUID: "removable", Device: "8:2"},
			})
			catalog, err := readCatalog(context.Background(), database, source)
			if err != nil {
				t.Fatal(err)
			}
			if got := catalog[filepath.Join(source, "album", "same.jpg")].Date; len(catalog) != 1 || got != "2020-02-02" {
				t.Fatalf("got %d entries and date %q, want only the removable volume's entry", len(catalog), got)
			}
		})
	}
}

func TestCatalogUsesCollectionUUIDAcrossVolumes(t *testing.T) {
	system := t.TempDir()
	mount := filepath.Join(system, "Pictures")
	source := filepath.Join(mount, "Collection")
	trash := filepath.Join(source, ".dtrash")
	if err := os.MkdirAll(trash, 0700); err != nil {
		t.Fatal(err)
	}
	database := catalogFixture(t, source)
	catalogSQL(t, database, `
UPDATE AlbumRoots SET identifier = 'volumeid:?uuid=system&fileuuid=collection-id',
                      specificPath = '/Pictures/Collection';
INSERT INTO Images VALUES (1, 1, 'photo.jpg', 1, 1);
`)
	stubCatalogMounts(t, []catalogMount{
		{Target: system, UUID: "system", Device: "8:1"},
		{Target: mount, UUID: "data", Device: "8:2"},
	})
	for marker, want := range map[string]int{"other-uuid": 0, "collection-id": 1} {
		if err := os.WriteFile(filepath.Join(trash, "digikam.uuid"), []byte(marker+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		catalog, err := readCatalog(context.Background(), database, source)
		if err != nil {
			t.Fatal(err)
		}
		if len(catalog) != want {
			t.Fatalf("with marker %q, got %d entries, want %d", marker, len(catalog), want)
		}
	}
}
