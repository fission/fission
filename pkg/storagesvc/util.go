// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package storagesvc

import (
	"errors"
	"net/url"
	"regexp"
	"strings"
)

// Both the CLI and existing Packages use direct S3 links. The fetcher
// also produces storage service URLs with an id query parameter.
func archiveReference(storage Storage, raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		// The parser error embeds the URL, which can contain credentials.
		return "", errors.New("invalid archive URL")
	}
	if s3, ok := storage.(s3Storage); ok {
		if key, found := s3.archiveKey(u); found {
			return key, nil
		}
	}
	return u.Query().Get("id"), nil
}

var awsS3Host = regexp.MustCompile(`^s3([.-][a-z0-9-]+)*\.amazonaws\.com(\.cn)?$`)

func (ss s3Storage) archiveKey(u *url.URL) (string, bool) {
	if u.Scheme != "https" && u.Scheme != "http" {
		return "", false
	}
	endpoint, _, _ := parseS3Endpoint(ss.endpoint)
	isEndpoint := func(host string) bool {
		return (endpoint != "" && strings.EqualFold(host, endpoint)) ||
			awsS3Host.MatchString(strings.SplitN(host, ":", 2)[0])
	}
	// URL.Path is decoded once. Keep leading slashes in the actual key.
	key := strings.TrimPrefix(u.Path, "/")
	host := strings.ToLower(u.Host)
	if suffix, ok := strings.CutPrefix(host, strings.ToLower(ss.bucketName)+"."); ok && isEndpoint(suffix) {
		return key, true
	}
	if isEndpoint(host) {
		return strings.CutPrefix(key, ss.bucketName+"/")
	}
	return "", false
}

func getDifferenceOfLists(firstList []string, secondList []string) []string {
	tempMap := make(map[string]int)
	differenceList := make([]string, 0)

	for _, item := range firstList {
		tempMap[item] = 1
	}

	for _, item := range secondList {
		_, ok := tempMap[item]
		if ok {
			delete(tempMap, item)
		}
	}

	for k := range tempMap {
		differenceList = append(differenceList, k)
	}

	return differenceList
}
