# mobile-media

mobile-media is a command-line tool that exports a space-saving copy of your digiKam photo and video library for your phone. It copies recent media at original quality, compresses older media and videos over 1 GB. The source library stays untouched. Preserves existing albums and metadata such as GPS coordinates and adds digiKam-specific metadata such as tags.

## Export your library

Install Go 1.27 or later, ExifTool, FFmpeg with FFprobe and libx265, ImageMagick, `sqlite3`, and `findmnt`.

By default, the tool reads `~/Pictures/digiKam` and writes to `~/Pictures/MobileMedia`. Preview the changes first, then create or update the archive.

```sh
go run . --dry-run
go run . --export
```

See the [export guide](docs/export.md) for custom paths, test batches, and archive updates.

## Estimate storage

Run `go run . --stats` to analyze `~/Pictures` and estimate archive size. This mode needs only Go, ExifTool, and FFprobe and works without digiKam. See the [statistics guide](docs/statistics.md) for custom paths and how to interpret the estimate or view the [example output](docs/example-stats.md) to get an idea of what you will see.

It can compress my library containing 22.2 GB of photos and 106.9 GB of videos to 3.1 GB and 3.4 GB respectively without substantial loss of quality (assuming the 6 months original files period is set to 0; default values for everything else), making it fit comfortably on my phone for mobile access without the need for an internet connection when viewing media nor any need for proprietary cloud services.

Example picture (5.8 MB to 1.0 MB):
![original picture](docs/samples/IMG_20260605_171143907_original.jpg)
![compressed picture](docs/samples/IMG_20260605_171143907_default_export.jpg)

## Proposed setup

Use [Nextcloud](https://nextcloud.com) and [FolderSync](https://play.google.com/store/apps/details?id=dk.tacit.android.foldersync.lite).

In Nextcloud's desktop client, ignore file name `.MobileMedia.mobile-media` (this is a directory that this app writes to frequently).

In FolderSync, add a folder pair of sync type "to right folder" where the left folder is your export folder of mobile-media in Nextcloud and the right folder is on your phone. Make sure to check "Sync deletions" in tab "Sync options".

For viewing the media, use [Aves Libre](https://f-droid.org/packages/deckers.thibault.aves.libre).

Requires digiKam with SQLite. Developed with digiKam 9.1.0. Not tested with other versions but the DB connection is read-only, so just give it a try.
