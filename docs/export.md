# Export a mobile archive

mobile-media builds a separate folder of photos and videos from a local digiKam collection. It preserves the album folder structure, resolves filename collisions after conversion, and skips the digiKam trash.

## Requirements and paths

Every export mode, including previews, requires Go 1.27 or later, ExifTool, FFprobe, `sqlite3`, and `findmnt`. Converting photos requires ImageMagick's `magick` command, and converting videos requires FFmpeg with libx265.

| Flag | Default for archive exports |
| --- | --- |
| `--source` | `~/Pictures/digiKam` |
| `--destination` | `~/Pictures/MobileMedia` |
| `--digikam-db` | `digikam4.db` in the configured collection, even when `--source` is overridden |
| `--workers` | `6` concurrent metadata inspection processes |

The source must be a cataloged local collection or a folder inside one. The exporter opens digiKam's core SQLite catalog read-only. It uses the stored volume identifier to locate the collection, then matches the album path and filename. It skips media hidden by another mounted filesystem. If the collection root is reached through a different volume, its digiKam collection UUID file must match the catalog. Volume labels must identify a single mount.

Edit the built-in paths and conversion settings in [config.go](../internal/config.go).

## What gets exported

The exporter copies photos and videos from the last six calendar months without re-encoding, except that it converts videos over 1 GB regardless of age. Older photos become JPEGs with a longest edge of up to 2,048 pixels at quality 85. Converted videos become HEVC MP4 files bounded by 1280 × 720 in landscape or 720 × 1280 in portrait, with a target video bitrate of 1,000 kb/s and AAC audio when present. Conversions avoid upscaling.

The exporter uses digiKam's recorded creation date for both the age cutoff and the exported capture timestamp. Dates without a UTC offset use the exporter's local timezone, which can shift the recorded instant for media captured in another timezone or change the age classification near the cutoff.

ExifTool embeds the catalog's capture dates, tags and their hierarchy, star ratings, default titles and captions, and GPS in completed outputs. You can leave digiKam sidecar generation disabled. The exporter omits pick and color labels.

## Preview and test

```sh
go run . --dry-run
```

The initial preview lists copies and conversions and flags unidentifiable or uncataloged media, missing or invalid dates, and occupied destination paths. With an existing archive, it also shows metadata updates, relocations, and removals. When overriding paths, use the same flags for the preview and the export.

To inspect real outputs in a gallery app such as Aves Libre, choose a small cataloged album and an unsynced destination.

```sh
go run . --sample-export --source ~/Pictures/digiKam/Sample --destination /tmp/sample-output
```

Sample exports require both paths. The destination must be separate from the source and the configured archive. The command publishes completed files without overwriting existing ones.

## Create and update the archive

```sh
go run . --export
```

Keep the hidden state directory alongside the archive. For the default destination, it is named `.MobileMedia.mobile-media`. It holds ownership records, the export lock, and temporary renders. The exporter treats files that were already present before export as unrelated. External changes to managed files block their update or removal.

When the source and its copy or conversion plan stay the same, the exporter updates metadata without re-encoding. An upgrade that changes how metadata is written can refresh existing managed exports. The exporter finishes replacements before publishing them and removes stale owned files after applying updates.

An empty or incompletely scanned source blocks export. If at least 10 previously exported source files are missing and they account for more than 10% of the recorded archive, review the dry run and pass `--allow-large-prune` with `--export` to confirm the removals.

### Import and label media during an export

Once `--export` prints `Reading file metadata`, you can import and label new items in digiKam. The exporter has finished listing files and will pick up additions on the next run. While it shows `Enumerating regular files...`, an import can appear before its catalog entry is ready and stop the run.

Wait for the export to finish before moving, renaming, or deleting files already in the scan, or changing their labels if digiKam writes edits to those files. The exporter takes one catalog snapshot after file inspection. Catalog-only edits saved after that snapshot appear on the next run.

## Run automated tests

Run `go test ./...` from the repository root. Tests that require external media tools skip when those tools are unavailable.
