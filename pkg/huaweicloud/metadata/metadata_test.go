// SPDX-License-Identifier: Apache-2.0
// Copyright Authors of Cilium

package metadata

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func setupMockServer(t *testing.T, availabilityZone, vpcID string) *httptest.Server {
	t.Helper()

	mux := http.NewServeMux()

	mux.HandleFunc("/latest/meta-data/instance-id", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ecs-12345678-abcd"))
	})

	mux.HandleFunc("/latest/meta-data/instance-type", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("c7.large.4"))
	})

	mux.HandleFunc("/latest/meta-data/placement/availability-zone", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(availabilityZone))
	})

	mux.HandleFunc("/openstack/latest/meta_data.json", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		err := json.NewEncoder(w).Encode(map[string]any{
			"availability_zone": availabilityZone,
			"meta": map[string]string{
				"vpc_id": vpcID,
			},
		})
		require.NoError(t, err)
	})

	return httptest.NewServer(mux)
}

func overrideMetadataURLs(t *testing.T, serverURL string) {
	t.Helper()

	originalEC2URL := metadataEC2URL
	originalOpenStackURL := metadataOpenStackURL

	metadataEC2URL = serverURL + "/latest/meta-data"
	metadataOpenStackURL = serverURL + "/openstack/latest/meta_data.json"

	t.Cleanup(func() {
		metadataEC2URL = originalEC2URL
		metadataOpenStackURL = originalOpenStackURL
	})
}

func TestGetInstanceID(t *testing.T) {
	server := setupMockServer(t, "cn-north-4a", "vpc-0123456789abcdef")
	t.Cleanup(server.Close)
	overrideMetadataURLs(t, server.URL)

	instanceID, err := GetInstanceID(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "ecs-12345678-abcd", instanceID)
}

func TestGetInstanceType(t *testing.T) {
	server := setupMockServer(t, "cn-north-4a", "vpc-0123456789abcdef")
	t.Cleanup(server.Close)
	overrideMetadataURLs(t, server.URL)

	instanceType, err := GetInstanceType(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "c7.large.4", instanceType)
}

func TestGetZoneID(t *testing.T) {
	server := setupMockServer(t, "cn-north-4a", "vpc-0123456789abcdef")
	t.Cleanup(server.Close)
	overrideMetadataURLs(t, server.URL)

	zoneID, err := GetZoneID(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "cn-north-4a", zoneID)
}

func TestGetRegionID(t *testing.T) {
	server := setupMockServer(t, "cn-north-4a", "vpc-0123456789abcdef")
	t.Cleanup(server.Close)
	overrideMetadataURLs(t, server.URL)

	regionID, err := GetRegionID(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "cn-north-4", regionID)
}

func TestGetVPCID(t *testing.T) {
	server := setupMockServer(t, "cn-north-4a", "vpc-0123456789abcdef")
	t.Cleanup(server.Close)
	overrideMetadataURLs(t, server.URL)

	vpcID, err := GetVPCID(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "vpc-0123456789abcdef", vpcID)
}

func TestGetVPCIDMissing(t *testing.T) {
	server := setupMockServer(t, "cn-north-4a", "")
	t.Cleanup(server.Close)
	overrideMetadataURLs(t, server.URL)

	vpcID, err := GetVPCID(context.Background())
	require.Error(t, err)
	assert.Empty(t, vpcID)
	assert.Contains(t, err.Error(), "vpc_id not found")
}
