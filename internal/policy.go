package internal

import "time"

func retentionCutoff(now time.Time) time.Time {
	first := time.Date(now.Year(), now.Month()-retentionMonths, 1, now.Hour(), now.Minute(), now.Second(), now.Nanosecond(), now.Location())
	lastDay := time.Date(first.Year(), first.Month()+1, 0, 12, 0, 0, 0, now.Location()).Day()
	return first.AddDate(0, 0, min(now.Day(), lastDay)-1)
}

func (file *mediaFile) needsConversion(older bool) bool {
	return ((file.kind == photo || file.kind == video) && older) || file.oversizedVideo()
}

func (file *mediaFile) oversizedVideo() bool {
	return file.kind == video && file.bytes > largeVideoBytes
}
