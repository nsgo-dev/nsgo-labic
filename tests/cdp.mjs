// Minimal Chrome DevTools Protocol client used by the browser checks.
// No dependencies: node's global WebSocket and fetch are enough.
import { spawn } from "node:child_process";
import { mkdtempSync, readFileSync, rmSync } from "node:fs";
import { createServer } from "node:http";
import { tmpdir } from "node:os";
import { join, extname } from "node:path";
import { readFile } from "node:fs/promises";

export const chromePath =
  process.env.CHROME_PATH ??
  "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome";

const types = {
  ".html": "text/html; charset=utf-8",
  ".png": "image/png",
  ".svg": "image/svg+xml",
  ".css": "text/css; charset=utf-8",
  ".js": "text/javascript; charset=utf-8",
};

export function serve(root) {
  const server = createServer(async (req, res) => {
    const path = decodeURIComponent(new URL(req.url, "http://x").pathname);
    const rel = path === "/" ? "index.html" : path.slice(1);
    try {
      const body = await readFile(join(root, rel));
      res.writeHead(200, { "content-type": types[extname(rel)] ?? "application/octet-stream" });
      res.end(body);
    } catch {
      res.writeHead(404).end("not found");
    }
  });
  return new Promise((resolve) => {
    server.listen(0, "127.0.0.1", () => {
      const { port } = server.address();
      resolve({ url: `http://127.0.0.1:${port}`, close: () => { server.close(); server.closeAllConnections(); } });
    });
  });
}

class Connection {
  constructor(socket) {
    this.socket = socket;
    this.id = 0;
    this.pending = new Map();
    this.events = new Map();
    // Without this, a crash of Chrome leaves callers waiting forever.
    socket.addEventListener("close", () => {
      for (const { reject } of this.pending.values()) reject(new Error("Chrome closed the connection"));
      this.pending.clear();
    });
    socket.addEventListener("message", (event) => {
      const message = JSON.parse(event.data);
      if (message.id && this.pending.has(message.id)) {
        const { resolve, reject } = this.pending.get(message.id);
        this.pending.delete(message.id);
        message.error ? reject(new Error(message.error.message)) : resolve(message.result);
        return;
      }
      if (message.method) {
        for (const handler of this.events.get(message.method) ?? []) handler(message);
      }
    });
  }

  send(method, params = {}, sessionId) {
    const id = ++this.id;
    const payload = { id, method, params };
    if (sessionId) payload.sessionId = sessionId;
    return new Promise((resolve, reject) => {
      this.pending.set(id, { resolve, reject });
      this.socket.send(JSON.stringify(payload));
    });
  }

  on(method, handler) {
    if (!this.events.has(method)) this.events.set(method, []);
    this.events.get(method).push(handler);
  }

  waitFor(method, timeout = 15000) {
    return new Promise((resolve, reject) => {
      const timer = setTimeout(() => reject(new Error(`timed out waiting for ${method}`)), timeout);
      const handler = (message) => {
        clearTimeout(timer);
        resolve(message);
      };
      this.on(method, handler);
    });
  }
}

export async function launch() {
  const profile = mkdtempSync(join(tmpdir(), "nsgo-labic-chrome-"));
  const child = spawn(chromePath, [
    "--headless=new",
    "--disable-gpu",
    "--hide-scrollbars",
    "--no-first-run",
    "--no-default-browser-check",
    // Without a keyring that answers, Chrome holds every request for the 25 seconds of a D-Bus timeout.
    "--password-store=basic",
    "--remote-debugging-port=0",
    `--user-data-dir=${profile}`,
    "about:blank",
  ], { stdio: "ignore" });

  let exited = false;
  const exit = new Promise((resolve) => {
    for (const event of ["exit", "error"]) child.once(event, () => { exited = true; resolve(); });
  });
  let socket;
  // Also runs after a failed start, because a live child keeps node running.
  const close = async () => {
    try { socket?.close(); } catch {}
    child.kill("SIGKILL");
    await exit;
    for (let attempt = 0; attempt < 5; attempt += 1) {
      try {
        rmSync(profile, { recursive: true, force: true });
        return;
      } catch {
        await new Promise((r) => setTimeout(r, 100));
      }
    }
  };
  try {
    return await connect();
  } catch (error) {
    await close();
    throw error;
  }

  async function connect() {
    const portFile = join(profile, "DevToolsActivePort");
    let port;
    for (let i = 0; i < 300 && !port && !exited; i += 1) {
      await new Promise((r) => setTimeout(r, 100));
      try {
        port = readFileSync(portFile, "utf8").split("\n")[0].trim();
      } catch {}
    }
    if (!port) throw new Error(exited ? "Chrome did not start" : "Chrome did not expose a debugging port");

    const version = await (await fetch(`http://127.0.0.1:${port}/json/version`)).json();
    socket = new WebSocket(version.webSocketDebuggerUrl);
    await new Promise((resolve, reject) => {
      socket.addEventListener("open", resolve, { once: true });
      socket.addEventListener("error", reject, { once: true });
    });
    const connection = new Connection(socket);

    const { targetId } = await connection.send("Target.createTarget", { url: "about:blank" });
    const { sessionId } = await connection.send("Target.attachToTarget", { targetId, flatten: true });

    const consoleErrors = [];
    for (const method of ["Runtime.exceptionThrown", "Log.entryAdded"]) {
      connection.on(method, (message) => {
        const entry = message.params?.entry ?? message.params?.exceptionDetails;
        const text = entry?.text ?? entry?.exception?.description ?? "unknown error";
        if (message.method === "Runtime.exceptionThrown" || entry?.level === "error") {
          consoleErrors.push(text);
        }
      });
    }

    await connection.send("Page.enable", {}, sessionId);
    await connection.send("Runtime.enable", {}, sessionId);
    await connection.send("Log.enable", {}, sessionId);

    const evaluate = async (expression) => {
      const { result, exceptionDetails } = await connection.send("Runtime.evaluate", {
        expression,
        returnByValue: true,
        awaitPromise: true,
      }, sessionId);
      if (exceptionDetails) throw new Error(exceptionDetails.text);
      return result.value;
    };

    const resize = (width, height) => connection.send("Emulation.setDeviceMetricsOverride", {
      width,
      height,
      deviceScaleFactor: 1,
      mobile: width < 600,
    }, sessionId);

    const navigate = async (url) => {
      const loaded = connection.waitFor("Page.loadEventFired");
      await connection.send("Page.navigate", { url }, sessionId);
      await loaded;
      await evaluate("document.fonts.ready.then(() => true)");
    };

    return { connection, sessionId, evaluate, resize, navigate, close, consoleErrors };
  }
}
