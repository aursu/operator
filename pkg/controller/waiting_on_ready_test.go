// This file is part of MinIO Operator
// Copyright (c) 2026 MinIO, Inc.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU Affero General Public License for more details.
//
// You should have received a copy of the GNU Affero General Public License
// along with this program.  If not, see <http://www.gnu.org/licenses/>.

package controller

import (
	"context"
	"crypto/tls"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// A WaitingOnReady left by an Operator up to v7.1.1-aursu.17 is cleared, does
// not hold the sync, and leaves the Operator's shared transport verifying
// certificates (fork note 78). Before, the sync called MinIOHealthCheck,
// which set InsecureSkipVerify on that transport until the process restarted.
func TestWaitForPools_WaitingOnReadyLeftByAnOlderOperator(t *testing.T) {
	b := newModeBench(t, true)
	var trace strings.Builder
	b.syncs(&trace, 4)
	// as createTransport builds it (operator.go)
	b.c.transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}

	tenant := b.tenant()
	now := metav1.Now()
	tenant.Status.WaitingOnReady = &now
	if _, err := b.minio.MinioV2().Tenants("ns").UpdateStatus(context.Background(), tenant, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}

	trace.Reset()
	b.syncs(&trace, 1)
	if strings.Contains(trace.String(), ErrMinIONotReady.Error()) || strings.Contains(trace.String(), "MinIO is restarting") {
		t.Fatalf("the sync waited on WaitingOnReady:\n%s", trace.String())
	}
	if got := b.tenant().Status.WaitingOnReady; got != nil {
		t.Fatalf("WaitingOnReady = %v, want it cleared", got)
	}
	if b.c.getTransport().TLSClientConfig.InsecureSkipVerify {
		t.Fatal("the sync turned off certificate verification on the shared transport")
	}
}
