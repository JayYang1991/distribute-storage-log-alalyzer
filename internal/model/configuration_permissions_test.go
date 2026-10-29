package model

import "testing"

func TestDefaultViewAndExplicitConfigurationPermissions(t *testing.T) {
	for _, existing := range [][]string{nil, {PermArchiveView}} {
		u := &User{Role: RoleUser, Permissions: existing}
		for _, permission := range DefaultViewPermissions {
			if !u.HasPermission(permission) {
				t.Errorf("missing default view %s", permission)
			}
		}
		for _, permission := range []string{PermCategoryManage, PermPreprocessManage, PermChartScriptManage, PermDiffManage, PermAIManage, PermDiagnosisManage, PermRuntimeManage, PermAlarmManage, PermRetentionManage, PermAuditClear, PermExtractScriptManage, PermToolManage, PermRuleEdit, PermUpgradeView} {
			if u.HasPermission(permission) {
				t.Errorf("write/admin permission granted by default: %s", permission)
			}
			granted := &User{Role: RoleUser, Permissions: []string{permission}}
			if !granted.HasPermission(permission) {
				t.Errorf("explicit grant ignored: %s", permission)
			}
		}
	}
	for _, permission := range DefaultViewPermissions {
		if (&User{Role: RoleToken}).HasPermission(permission) {
			t.Errorf("API token inherited human default: %s", permission)
		}
		if (&User{Role: "guest"}).HasPermission(permission) {
			t.Errorf("share guest inherited human default: %s", permission)
		}
	}
}
