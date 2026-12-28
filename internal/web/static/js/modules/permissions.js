// Configuration changes require explicit grants; browsing and task ownership are independent.
(function () {
  const app = window.app;
  Object.assign(app, {
    hasConfigurationPermission(permission) {
      return permission === "admin" ? this.currentUser?.role === "admin" : this.hasPermission(permission);
    },
    configurationWritePermission(url, method = "GET", body = null) {
      if (["GET", "HEAD", "OPTIONS"].includes(method.toUpperCase())) return "";
      const path = url.split("?")[0];
      const routes = [
        ["/api/categories", "category:manage"], ["/api/preprocess/rules", "preprocess:manage"],
        ["/api/chart-scripts", "chart_script:manage"], ["/api/extract-scripts", "extract_script:manage"],
        ["/api/tools", "tool:manage"], ["/api/diff/config-profiles", "diff:manage"],
        ["/api/ai/knowledge", "ai:manage"], ["/api/ai/glossary/import", "ai:manage"],
        ["/api/diagnosis/config", "diagnosis:manage"], ["/api/diagnosis/runtimes/upgrade", "admin"],
        ["/api/diagnosis/runtimes", "runtime:manage"], ["/api/diagnosis/client-packages/config-template", "runtime:manage"],
        ["/api/settings/retention", "retention:manage"], ["/api/alarms", "alarm:manage"],
        ["/api/audit/clear", "audit:clear"], ["/api/audit/im-actions/clear", "audit:clear"], ["/api/logs/clear", "audit:clear"], ["/api/ai/noise/import", "noise:add"]
      ];
      // Preview and matching APIs do not persist configuration.
      if (["/api/preprocess/test", "/api/extract-scripts/test", "/api/diff/config-profiles/test"].includes(path)) return "";
      if (path.startsWith("/api/ai/config") && (url.includes("scope=system") || body?.scope === "system")) return "ai:manage";
      return routes.find(([prefix]) => path === prefix || path.startsWith(prefix + "/"))?.[1] || "";
    },
    applyConfigurationPermissions(root = document) {
      root.querySelectorAll("[data-view-permission]").forEach(node => { node.hidden = !this.hasPermission(node.dataset.viewPermission); });
      const nodes = [...root.querySelectorAll("[data-config-permission]")];
      if (root.matches?.("[data-config-permission]")) nodes.push(root);
      nodes.forEach(node => {
        const allowed = this.hasConfigurationPermission(node.dataset.configPermission);
        node.setAttribute("aria-disabled", String(!allowed && !node.matches("form")));
        const lock = (control, hide = false) => {
          if (!allowed) {
            if (!control.dataset.permissionLocked) control.dataset.permissionWasDisabled = String(control.disabled);
            control.dataset.permissionLocked = "true";
            control.disabled = true;
            if (hide) {
              control.hidden = true;
              if (control.style) control.style.display = "none";
            }
          } else if (control.dataset.permissionLocked) {
            control.disabled = control.dataset.permissionWasDisabled === "true";
            if (hide) {
              control.hidden = false;
              if (control.style && control.style.display === "none") control.style.display = "";
            }
            delete control.dataset.permissionLocked; delete control.dataset.permissionWasDisabled;
          }
        };
        if (node.matches("form")) {
          node.querySelectorAll("input, textarea, select").forEach(c => lock(c, false));
          node.querySelectorAll("button[type=submit], button:not([type])").forEach(c => lock(c, true));
        } else if ("disabled" in node || node.tag === "button" || node.matches?.("button, input, select, textarea")) {
          // 独立设置与管理操作按钮：无权限时坚决隐藏，严禁展示后点击无响应
          lock(node, true);
        } else {
          node.style = node.style || {};
          node.style.pointerEvents = allowed ? "" : "none";
          node.style.cursor = allowed ? "" : "default";
          if (!allowed) {
            if (node.title && !node.dataset.origTitle) node.dataset.origTitle = node.title;
            if (node.title) node.title = "当前用户只读（无修改权限）";
          } else if (node.dataset?.origTitle) {
            node.title = node.dataset.origTitle;
            delete node.dataset.origTitle;
          }
        }
      });
    },
    initConfigurationPermissions() {
      this.applyConfigurationPermissions();
      if (this.configurationObserver) return;
      this.configurationObserver = new MutationObserver(records => {
        records.forEach(record => record.addedNodes.forEach(node => {
          if (node.nodeType === 1) this.applyConfigurationPermissions(node);
        }));
      });
      this.configurationObserver.observe(document.body, {childList: true, subtree: true});
    }
  });
})();
