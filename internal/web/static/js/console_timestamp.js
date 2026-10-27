// Keep native object inspection, formatting placeholders and console receivers.
(function installConsoleTimestamps(root) {
  if (!root.console || root.console.__distLogTimestamped) return;
  const target = root.console;
  ["log", "info", "warn", "error", "debug", "trace", "assert"].forEach((name) => {
    const original = target[name];
    if (typeof original !== "function") return;
    target[name] = function (...args) {
      if (name === "assert" && args.shift()) return;
      const stamp = `[${new Date().toISOString()}]`;
      // Prefix the format string, rather than adding an argument before it.
      if (typeof args[0] === "string") args[0] = `${stamp} ${args[0].replace(/\n/g, `\n${stamp} `)}`;
      else args.unshift(stamp);
      if (name === "assert") args.unshift(false);
      return original.apply(target, args);
    };
  });
  Object.defineProperty(target, "__distLogTimestamped", { value: true });
})(globalThis);
