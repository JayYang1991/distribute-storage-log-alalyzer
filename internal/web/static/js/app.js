// 分布式系统日志分析系统 前端应用总入口与生命周期管理 (原生纯JS，零外部网络依赖)

// 全局运行时未捕获异常监控与错误边界 (Global Error Boundary)
window.addEventListener("error", (event) => {
  console.error("【前端运行时异常捕获】", event.error || event.message);
  if (window.app && typeof window.app.showNotification === "function") {
    const msg = event.message || (event.error && event.error.message) || "未知前端脚本异常";
    window.app.showNotification(`界面脚本异常: ${msg}`, "danger");
  }
});

window.addEventListener("unhandledrejection", (event) => {
  console.error("【前端异步未捕获异常】", event.reason);
  if (window.app && typeof window.app.showNotification === "function") {
    const reasonMsg = event.reason?.message || event.reason || "异步处理异常";
    window.app.showNotification(`异步任务异常: ${reasonMsg}`, "danger");
  }
});

window.addEventListener("DOMContentLoaded", () => {
  if (window.app && typeof window.app.init === "function") {
    window.app.init();
  } else {
    console.error("Critical error: app core module is not loaded.");
  }
});

