# Collection statistics

The stats command recursively analyzes a directory and estimates how much storage a mobile archive would use. It reads regular files and skips symlinks inside the source. It prints the report to standard output and progress to standard error. Large collections on hard drives can take tens of minutes to scan.

## Run a scan

Install Go 1.27 or later, ExifTool, and FFprobe.

```sh
go run . --stats
go run . --stats --source /path/to/collection > collection-stats.txt
```

The default source is all of `~/Pictures`, including media outside digiKam and any existing archive stored there. To estimate storage for the default export source, pass `--source ~/Pictures/digiKam`. Use `--workers N` to change the maximum number of concurrent inspection processes.

## Example output

Confer [example-stats.md](example-stats.md).

## Read the report

ExifTool identifies media formats. Known media extensions let the report account for damaged or unsupported files when ExifTool cannot identify them. FFprobe inspects video streams for duration, resolution, codec, and frame rate. The report excludes audio files without a motion-video stream from media totals.

The six-calendar-month cutoff is measured from the start of the scan. The report uses embedded capture or creation dates when available and filesystem modification time otherwise. Check the date-source breakdown to see how often the report falls back to modification time. The [export](export.md) uses digiKam catalog dates, so its age assignments can differ.

The projection combines measured sizes for media copied without re-encoding, modeled JPEG sizes for older photos, and several bitrate scenarios for videos that need conversion. The report lists its assumptions and identifies cases where original file size serves as a proxy for missing metadata. GB and Mb/s use decimal units.
