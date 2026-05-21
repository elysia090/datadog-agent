// Unless explicitly stated otherwise all files in this repository are licensed
// under the Apache License Version 2.0.
// This product includes software developed at Datadog (https://www.datadoghq.com/).
// Copyright 2016-present Datadog, Inc.

package installtest

import (
	"fmt"
	"path/filepath"
	"testing"

	"github.com/DataDog/datadog-agent/test/e2e-framework/testing/components"
	windowsCommon "github.com/DataDog/datadog-agent/test/new-e2e/tests/windows/common"
	windowsAgent "github.com/DataDog/datadog-agent/test/new-e2e/tests/windows/common/agent"
)

// TestAgentUserKeepRights verifies the DDAGENTUSER_KEEP_RIGHTS opt-out flow:
//
//  1. Default install grants ddagentuser the four expected rights
//     (SeServiceLogonRight + the three SeDeny*LogonRight assignments).
//  2. After an operator removes ddagentuser from SeDenyNetworkLogonRight to
//     allow the Agent to reach network resources, reinstalling with
//     DDAGENTUSER_KEEP_RIGHTS=1 must preserve that customization while still
//     ensuring SeServiceLogonRight is present so the service can start.
func TestAgentUserKeepRights(t *testing.T) {
	s := &agentKeepRightsSuite{}
	Run(t, s)
}

type agentKeepRightsSuite struct {
	baseAgentMSISuite
}

func (s *agentKeepRightsSuite) TestKeepRightsPreservesCustomDeny() {
	vm := s.Env().RemoteHost
	const username = "ddagentuser"

	// 1. Default install — installer grants the standard rights baseline.
	_ = s.installAgentPackage(vm, s.AgentPackage)

	t := s.newTester(vm)
	if !t.TestInstallExpectations(s.T()) {
		s.T().FailNow()
	}

	// Sanity check: ddagentuser starts with all four expected rights.
	rights, err := windowsCommon.GetUserRightsForUser(vm, username)
	s.Require().NoError(err, "should read ddagentuser rights after default install")
	s.Require().Contains(rights, "SeDenyNetworkLogonRight",
		"baseline install must grant SeDenyNetworkLogonRight before opt-out scenario")
	s.Require().Contains(rights, "SeServiceLogonRight",
		"baseline install must grant SeServiceLogonRight")

	// 2. Simulate operator customization: remove ddagentuser from SeDenyNetworkLogonRight.
	s.removeUserFromRight(vm, username, "SeDenyNetworkLogonRight")

	// Confirm the customization stuck before re-applying the MSI.
	rights, err = windowsCommon.GetUserRightsForUser(vm, username)
	s.Require().NoError(err, "should re-read ddagentuser rights after customization")
	s.Require().NotContains(rights, "SeDenyNetworkLogonRight",
		"customization step must drop SeDenyNetworkLogonRight from ddagentuser")

	// 3. Reinstall (same MSI) with DDAGENTUSER_KEEP_RIGHTS=1. The installer must
	// skip re-applying the SeDeny* rights so the operator customization survives.
	if !s.Run("reinstall with DDAGENTUSER_KEEP_RIGHTS=1", func() {
		_, err := s.InstallAgent(vm,
			windowsAgent.WithPackage(s.AgentPackage),
			windowsAgent.WithKeepUserRights("1"),
			windowsAgent.WithInstallLogFile(filepath.Join(s.SessionOutputDir(), "keep-rights-reinstall.log")),
		)
		s.Require().NoError(err, "should reinstall agent with DDAGENTUSER_KEEP_RIGHTS=1")
	}) {
		s.T().FailNow()
	}

	// 4. The customization must persist; SeServiceLogonRight must still be granted.
	rights, err = windowsCommon.GetUserRightsForUser(vm, username)
	s.Require().NoError(err, "should read ddagentuser rights after keep-rights reinstall")
	s.Assert().NotContains(rights, "SeDenyNetworkLogonRight",
		"DDAGENTUSER_KEEP_RIGHTS=1 must not re-add ddagentuser to SeDenyNetworkLogonRight")
	s.Assert().Contains(rights, "SeServiceLogonRight",
		"SeServiceLogonRight must always be granted, even with DDAGENTUSER_KEEP_RIGHTS=1")

	s.uninstallAgentAndRunUninstallTests(t)
}

// removeUserFromRight strips a single user from a user-rights assignment by
// exporting the local security policy, removing the entry, and re-importing it.
func (s *agentKeepRightsSuite) removeUserFromRight(vm *components.RemoteHost, user, right string) {
	sid, err := windowsCommon.GetSIDForUser(vm, user)
	s.Require().NoError(err, "should resolve SID for %s", user)

	// Build a PowerShell snippet that:
	//   1. Exports the current user-rights policy
	//   2. Strips both the username and the SID form from the chosen right
	//   3. Re-imports the modified policy
	// We accept either ",<token>" or "<token>," to handle the token being the
	// first, last, or middle entry in the comma-separated list.
	script := fmt.Sprintf(`
$ErrorActionPreference = "Stop"
$cfg  = "$env:TEMP\dd-keep-rights.cfg"
$sdb  = "$env:TEMP\dd-keep-rights.sdb"
secedit /export /areas USER_RIGHTS /cfg $cfg | Out-Null

$contents = Get-Content $cfg
$pattern  = '^%s\s*=\s*(.*)$'
$updated  = foreach ($line in $contents) {
    if ($line -match $pattern) {
        $values = $matches[1] -split ','
        $kept   = $values | Where-Object {
            $token = $_.Trim()
            $token -ne '%s' -and $token -ne '*%s'
        }
        '%s = ' + ($kept -join ',')
    } else {
        $line
    }
}
Set-Content -Path $cfg -Value $updated -Encoding Unicode
secedit /configure /db $sdb /cfg $cfg /areas USER_RIGHTS /quiet
`, right, user, sid, right)

	_, err = vm.Execute(script)
	s.Require().NoError(err, "should remove %s from %s via secedit", user, right)
}
