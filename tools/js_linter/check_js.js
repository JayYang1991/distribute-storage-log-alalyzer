require('../../internal/web/static/js/console_timestamp.js');
// 零依赖高性能 JavaScript 语法与未声明变量静态扫描器 (Zero-dependency JS Linter)
// 基于 Node.js 原生内置模块，无需安装庞大的 npm 依赖
// 用法: node tools/js_linter/check_js.js [file1.js file2.js ...]

const fs = require('fs');
const path = require('path');
const vm = require('vm');

// 允许的全局对象与浏览器环境白名单
const GLOBAL_WHITELIST = new Set([
  'window', 'document', 'navigator', 'location', 'history', 'localStorage', 'sessionStorage',
  'console', 'performance', 'screen', 'setTimeout', 'clearTimeout', 'setInterval', 'clearInterval',
  'requestAnimationFrame', 'cancelAnimationFrame', 'fetch', 'XMLHttpRequest', 'WebSocket',
  'FormData', 'Blob', 'File', 'FileReader', 'URL', 'URLSearchParams', 'Headers', 'Request', 'Response',
  'Math', 'Date', 'JSON', 'RegExp', 'Array', 'Object', 'String', 'Number', 'Boolean', 'Set', 'Map',
  'Promise', 'Error', 'TypeError', 'RangeError', 'ReferenceError', 'SyntaxError', 'URIError',
  'parseInt', 'parseFloat', 'isNaN', 'isFinite', 'encodeURIComponent', 'decodeURIComponent',
  'encodeURI', 'decodeURI', 'btoa', 'atob', 'alert', 'confirm', 'prompt',
  'Infinity', 'NaN', 'undefined', 'null', 'true', 'false', 'arguments',
  // 应用级全局命名空间与第三方轻量级内联库
  'app', 'Chart', 'echarts', 'd3', 'bootstrap', 'Prism', 'hljs'
]);

// 递归查找指定目录下的所有 .js 文件
function findJsFiles(dir) {
  let results = [];
  if (!fs.existsSync(dir)) return results;
  const list = fs.readdirSync(dir);
  for (const file of list) {
    const fullPath = path.join(dir, file);
    const stat = fs.statSync(fullPath);
    if (stat.isDirectory()) {
      results = results.concat(findJsFiles(fullPath));
    } else if (file.endsWith('.js')) {
      results.push(fullPath);
    }
  }
  return results;
}

// 检查单个文件的 JS 语法合法性
function checkSyntax(filePath) {
  const code = fs.readFileSync(filePath, 'utf8');
  try {
    new vm.Script(code, { filename: filePath });
    return { ok: true, error: null };
  } catch (err) {
    return { ok: false, error: err };
  }
}

// 扫描可疑的裸变量使用 (如直接在 if (xyz) 或复合条件 if (!a && b) 中读取未在该作用域内或白名单中的变量)
function scanUndeclaredPatterns(filePath) {
  const code = fs.readFileSync(filePath, 'utf8');
  const lines = code.split('\n');
  const warnings = [];

  const JS_KEYWORDS = new Set([
    'if', 'else', 'while', 'for', 'switch', 'case', 'break', 'continue', 'return',
    'try', 'catch', 'finally', 'throw', 'typeof', 'instanceof', 'new', 'delete',
    'void', 'in', 'of', 'var', 'let', 'const', 'function', 'class', 'import', 'export',
    'default', 'yield', 'await', 'async'
  ]);

  // 匹配类似 "if (varName)", "if (!varName)", 以及复合条件 "if (!a && b && ...)" 中的裸变量判断
  const bareCondRegex = /(?:&&|\|\||\()\s*!*([a-zA-Z_$][a-zA-Z0-9_$]*)\s*(?=[)&|])/g;

  lines.forEach((lineText, lineIdx) => {
    // 忽略注释行
    const trimmed = lineText.trim();
    if (trimmed.startsWith('//') || trimmed.startsWith('/*') || trimmed.startsWith('*')) {
      return;
    }

    if (!/\b(if|while)\s*\(/.test(lineText)) {
      return;
    }

    // 剔除字符串与模板字面量，避免将字符串内的 "(r_await)" 等误识为条件变量
    const codeOnly = lineText
      .replace(/"(?:[^"\\]|\\.)*"/g, '""')
      .replace(/'(?:[^'\\]|\\.)*'/g, "''")
      .replace(/`([^`\\]|\\.)*`/g, '""');

    // 仅提取 if (...) 或 while (...) 条件括号内部的表达式
    const condMatch = /\b(?:if|while)\s*\((.+?)\)(?:\s*\{|\s+[^{]|$)/.exec(codeOnly);
    if (!condMatch) {
      return;
    }
    const condExpr = '(' + condMatch[1] + ')';

    let match;
    while ((match = bareCondRegex.exec(condExpr)) !== null) {
      const varName = match[1];
      if (GLOBAL_WHITELIST.has(varName) || JS_KEYWORDS.has(varName)) continue;

      // 向上回溯当前作用域内是否存在 const / let / var / function / 参数定义 (适配大型模块长方法)
      let declared = false;
      const startLine = Math.max(0, lineIdx - 1500);
      for (let j = lineIdx - 1; j >= startLine; j--) {
        const prev = lines[j];
        const isDecl = new RegExp(`\\b(const|let|var|function|class)\\s+([a-zA-Z0-9_$,\\s{}]*\\b)?${varName}\\b|\\b${varName}\\s*[:=]`).test(prev) ||
                       (/\b(function|\w+)\s*\([^)]*\)\s*\{?/.test(prev) && new RegExp(`\\b${varName}\\b`).test(prev)) ||
                       new RegExp(`\\([a-zA-Z0-9_$,\\s]*\\b${varName}\\b[a-zA-Z0-9_$,\\s]*\\)\\s*=>`).test(prev) ||
                       new RegExp(`\\b${varName}\\b\\s*=>`).test(prev);
        if (isDecl) {
          declared = true;
          break;
        }
      }

      if (!declared) {
        warnings.push({
          line: lineIdx + 1,
          varName: varName,
          snippet: trimmed
        });
      }
    }
  });

  return warnings;
}

// 预先收集所有文件中定义的方法与成员函数
function collectDefinedMethods(files) {
  const defined = new Set([
    // 全局基础公共辅助方法 (在 core.js 或全局挂载)
    'api', 'showNotification', 'closeModal', 'openModal', 'confirmModal', 
    'showToast', 'toastSuccess', 'formatBytes', 'formatNumber', 'escape',
    'init'
  ]);
  const methodRegex = /^\s{2,4}(?:async\s+)?([a-zA-Z0-9_$]+)\s*\([^)]*\)\s*\{/gm;
  for (const f of files) {
    if (!fs.existsSync(f)) continue;
    const content = fs.readFileSync(f, 'utf8');
    let m;
    while ((m = methodRegex.exec(content)) !== null) {
      defined.add(m[1]);
    }
  }
  return defined;
}

// 扫描调用了不存在的 this.xxx() 方法
function scanUndefinedThisMethods(filePath, definedMethods) {
  const code = fs.readFileSync(filePath, 'utf8');
  const lines = code.split('\n');
  const errors = [];
  const thisCallRegex = /\bthis\.([a-zA-Z0-9_$]+)\s*\(/g;

  // 动态闭包或私有回调函数字段白名单，以及可能在内联 DOM 元素事件中调用的 DOM 原生方法
  const whitelist = new Set([
    '_confirmResolver', '_batchReqCountResolver',
    'closest', 'getAttribute', 'setAttribute', 'removeAttribute', 'hasAttribute',
    'querySelector', 'querySelectorAll', 'addEventListener', 'removeEventListener',
    'focus', 'blur', 'click', 'remove', 'contains', 'matches', 'append', 'prepend', 'replaceChildren'
  ]);

  lines.forEach((lineText, lineIdx) => {
    const trimmed = lineText.trim();
    if (trimmed.startsWith('//') || trimmed.startsWith('/*') || trimmed.startsWith('*')) {
      return;
    }
    let match;
    while ((match = thisCallRegex.exec(lineText)) !== null) {
      const fn = match[1];
      if (whitelist.has(fn)) continue;
      if (!definedMethods.has(fn)) {
        errors.push({
          line: lineIdx + 1,
          methodName: fn,
          snippet: trimmed
        });
      }
    }
  });

  return errors;
}

function main() {
  const isStrict = process.argv.includes('--strict');
  let rawArgs = process.argv.slice(2).filter(arg => arg !== '--strict');
  let targetFiles = rawArgs;
  const defaultDir = path.join(__dirname, '../../internal/web/static/js');
  if (targetFiles.length === 0) {
    targetFiles = findJsFiles(defaultDir);
  }

  if (targetFiles.length === 0) {
    console.log('未找到任何待检查的 JavaScript 文件。');
    process.exit(0);
  }

  console.log(`🔍 开始静态语法与变量/方法完整性体检，共 ${targetFiles.length} 个 JavaScript 脚本...`);
  let hasError = false;
  let totalChecked = 0;

  // 全量收集定义方法（跨模块扫描整个工程目录下的所有 JS 文件，避免局部检查时因原型链/mixin 丢失方法定义）
  const allProjectJsFiles = findJsFiles(defaultDir);
  const definedMethods = collectDefinedMethods(allProjectJsFiles);

  for (const file of targetFiles) {
    totalChecked++;
    const syntaxRes = checkSyntax(file);
    if (!syntaxRes.ok) {
      hasError = true;
      console.error(`❌ [语法错误 SyntaxError] ${file}`);
      console.error(`   ${syntaxRes.error.stack || syntaxRes.error.message}\n`);
      continue;
    }

    // 扫描未声明变量引用隐患
    const warnings = scanUndeclaredPatterns(file);
    if (warnings.length > 0) {
      for (const w of warnings) {
        if (isStrict) {
          hasError = true;
          console.error(`❌ [未定义变量错误 ReferenceError] ${file}:${w.line}`);
          console.error(`   变量 "${w.varName}" 未在上文作用域声明，禁止使用: ${w.snippet}\n`);
        } else {
          console.warn(`⚠️  [潜在未定义变量警告 Reference Warning] ${file}:${w.line}`);
          console.warn(`   变量 "${w.varName}" 未在上文作用域声明: ${w.snippet}`);
        }
      }
    }

    // 扫描未声明 this.xxx() 方法调用
    const methodErrors = scanUndefinedThisMethods(file, definedMethods);
    if (methodErrors.length > 0) {
      for (const me of methodErrors) {
        if (isStrict) {
          hasError = true;
          console.error(`❌ [未定义方法错误 TypeError] ${file}:${me.line}`);
          console.error(`   方法 "this.${me.methodName}()" 在任何模块中均未定义，调用必定失败: ${me.snippet}\n`);
        } else {
          console.warn(`⚠️  [潜在未定义方法警告] ${file}:${me.line}`);
          console.warn(`   方法 "this.${me.methodName}()" 未在已知模块中定义: ${me.snippet}`);
        }
      }
    }
  }

  if (hasError) {
    console.error(`\n❌ 检测到 JavaScript 语法或编译错误，请修复后再提交或发布！`);
    process.exit(1);
  } else {
    console.log(`\n✔ 全部 ${totalChecked} 个 JavaScript 文件语法校验通过，无阻断性错误！`);
    process.exit(0);
  }
}

main();
