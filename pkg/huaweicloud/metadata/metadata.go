// SPDX-License-Identifier: Apache-2.0
// Copyright Authors of Cilium

package metadata

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/cilium/cilium/pkg/safeio"
	"github.com/cilium/cilium/pkg/time"
)

var (
	// metadataEC2URL is the EC2-compatible metadata path.
	metadataEC2URL = "http://169.254.169.254/latest/meta-data"
	// metadataOpenStackURL is the OpenStack metadata path.
	metadataOpenStackURL = "http://169.254.169.254/openstack/latest/meta_data.json"
)

// openStackMetadata is the JSON structure returned by the OpenStack metadata endpoint.
type openStackMetadata struct {
	Meta struct {
		VPCID string `json:"vpc_id"`
	} `json:"meta"`
	AvailabilityZone string `json:"availability_zone"`
}

// GetInstanceID returns the instance ID from metadata.
func GetInstanceID(ctx context.Context) (string, error) {
	return getMetadata(ctx, "instance-id")
}

// GetInstanceType returns the instance type from metadata.
func GetInstanceType(ctx context.Context) (string, error) {
	return getMetadata(ctx, "instance-type")
}

// GetRegionID returns the region ID from metadata.
// HuaweiCloud does not expose a direct region-id path, so region is derived from AZ.
func GetRegionID(ctx context.Context) (string, error) {
	meta, err := getOpenStackMetadata(ctx)
	if err != nil {
		return "", err
	}

	az := meta.AvailabilityZone
	if az == "" {
		return "", fmt.Errorf("availability_zone not found in OpenStack metadata")
	}

	if len(az) > 1 {
		return az[:len(az)-1], nil
	}

	return az, nil
}

// GetZoneID returns the zone ID from metadata.
func GetZoneID(ctx context.Context) (string, error) {
	return getMetadata(ctx, "placement/availability-zone")
}

// GetVPCID returns the VPC ID that belongs to the ECS instance from metadata.
func GetVPCID(ctx context.Context) (string, error) {
	meta, err := getOpenStackMetadata(ctx)
	if err != nil {
		return "", err
	}

	if meta.Meta.VPCID == "" {
		return "", fmt.Errorf("vpc_id not found in OpenStack metadata")
	}

	return meta.Meta.VPCID, nil
}

// getMetadata gets metadata.
func getMetadata(ctx context.Context, path string) (string, error) {
	client := &http.Client{
		Timeout: time.Second * 10,
	}

	url := fmt.Sprintf("%s/%s", metadataEC2URL, path)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}

	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("metadata service returned status code %d for path %s", resp.StatusCode, path)
	}

	respBytes, err := safeio.ReadAllLimit(resp.Body, safeio.MB)
	if err != nil {
		return "", err
	}

	return string(respBytes), nil
}

// getOpenStackMetadata gets and parses OpenStack metadata JSON.
func getOpenStackMetadata(ctx context.Context) (*openStackMetadata, error) {
	client := &http.Client{
		Timeout: time.Second * 10,
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, metadataOpenStackURL, nil)
	if err != nil {
		return nil, err
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("OpenStack metadata service returned status code %d", resp.StatusCode)
	}

	respBytes, err := safeio.ReadAllLimit(resp.Body, safeio.MB)
	if err != nil {
		return nil, err
	}

	var meta openStackMetadata
	if err := json.Unmarshal(respBytes, &meta); err != nil {
		return nil, fmt.Errorf("failed to parse OpenStack metadata JSON: %w", err)
	}

	return &meta, nil
}
