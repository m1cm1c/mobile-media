package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
)

func sidecarHash(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("not a regular file: %q", path)
	}
	hash, err := canonicalXMPHash(file)
	if err != nil {
		return "", fmt.Errorf("parse XMP sidecar %q: %w", path, err)
	}
	after, err := file.Stat()
	if err != nil {
		return "", err
	}
	if stamp(info) != stamp(after) {
		return "", fmt.Errorf("sidecar changed while reading %q", path)
	}
	return hash, nil
}

// Keep namespace prefixes and element order while normalizing attribute order.
func canonicalXMPHash(reader io.Reader) (string, error) {
	decoder := xml.NewDecoder(reader)
	hash := sha256.New()
	encoder := xml.NewEncoder(hash)
	depth := 0
	hasRoot := false
	for {
		token, err := decoder.RawToken()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", err
		}
		switch element := token.(type) {
		case xml.StartElement:
			if depth == 0 && hasRoot {
				return "", errors.New("multiple XML root elements")
			}
			hasRoot = true
			depth++
			element.Name = qualifiedXMLName(element.Name)
			for i := range element.Attr {
				element.Attr[i].Name = qualifiedXMLName(element.Attr[i].Name)
			}
			slices.SortStableFunc(element.Attr, func(a, b xml.Attr) int {
				return strings.Compare(a.Name.Local, b.Name.Local)
			})
			token = element
		case xml.EndElement:
			depth--
			element.Name = qualifiedXMLName(element.Name)
			token = element
		case xml.CharData:
			if depth == 0 && strings.Trim(string(element), " \t\r\n\ufeff") != "" {
				return "", errors.New("unexpected text outside the XML root element")
			}
		}
		if err := encoder.EncodeToken(token); err != nil {
			return "", err
		}
	}
	if err := encoder.Close(); err != nil {
		return "", err
	}
	if !hasRoot {
		return "", errors.New("missing XML root element")
	}
	// Older export records contain an unprefixed hash of the raw bytes.
	return "xmp-v1:" + hex.EncodeToString(hash.Sum(nil)), nil
}

// RawToken puts the prefix in Space. Keep the qualified name as written
// instead of letting the encoder interpret the prefix as a namespace URI.
func qualifiedXMLName(name xml.Name) xml.Name {
	if name.Space == "" {
		return name
	}
	return xml.Name{Local: name.Space + ":" + name.Local}
}
