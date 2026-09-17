// 分布式系统日志分析系统 前端应用总入口与生命周期管理 (原生纯JS，零外部网络依赖)

window.addEventListener("DOMContentLoaded", () => {
  if (window.app && typeof window.app.init === "function") {
    window.app.init();
  } else {
    console.error("Critical error: app core module is not loaded.");
  }
});
