// Checks the two ways an agent is given the submit_output tool against each
// other and the MCP server against what it is to answer. pi's extension
// (submit-output.ts) builds the tool's parameters with typebox, the MCP
// server Claude Code gets (submit-output-mcp.ts) builds them as plain JSON
// Schema (jsonSchema in output-spec.ts); for each spec below both are built
// and must be the same JSON, typebox's own marks aside. Then the server is
// started over a pipe, as Claude Code starts it, and driven through a session:
// what it answers, the problems a bad call comes back with, the output a good
// one writes, and that it ends with its stdin. First of all, the keys the tool
// gives names are checked against testdata/tool_keys.json, which the
// webapp's toolKeys, naming them in the prompt, is checked against too.
//
// typebox is only installed inside pi, so the schemas are compared when pi
// is installed (globally, or where PI_PACKAGE says), and skipped, saying so,
// when it isn't; the server needs nothing but Node. Run by
// output_schema_test.go when Node 22.6 or later is installed, which loads
// TypeScript as it is: node --experimental-strip-types scripts/output-schema.ts

import { execFileSync, spawn } from "node:child_process";
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import * as nodeModule from "node:module";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { createInterface } from "node:readline";
import { fileURLToPath, pathToFileURL } from "node:url";
import { argsByName, jsonSchema, keysOf, toolDescription, unquoted } from "../output-spec.ts";
import type { Attribute, Spec } from "../output-spec.ts";

const worker = resolve(dirname(fileURLToPath(import.meta.url)), "..");

// An attribute of no type as the tool takes it: any JSON value but null,
// each kind named, never the empty schema.
const anyValue = {
	anyOf: [
		{ type: "string" },
		{ type: "number" },
		{ type: "boolean" },
		{ type: "array", items: {} },
		{ type: "object", properties: {}, additionalProperties: true },
	],
};

let failures = 0;
const fail = (what: string) => {
	failures++;
	console.error(`FAIL ${what}`);
};

// Where two JSON values first differ, or null when they are the same:
// objects key by key in any order, arrays item by item.
function difference(got: unknown, want: unknown, at = "$"): string | null {
	if (Array.isArray(got) || Array.isArray(want)) {
		if (!Array.isArray(got) || !Array.isArray(want)) return `${at}: ${JSON.stringify(got)} isn't ${JSON.stringify(want)}`;
		if (got.length !== want.length) return `${at}: ${got.length} items, want ${want.length}`;
		for (let i = 0; i < got.length; i++) {
			const d = difference(got[i], want[i], `${at}[${i}]`);
			if (d) return d;
		}
		return null;
	}
	if (typeof got === "object" && got !== null && typeof want === "object" && want !== null) {
		const g = got as Record<string, unknown>;
		const w = want as Record<string, unknown>;
		for (const k of Object.keys(w)) if (!Object.hasOwn(g, k)) return `${at}.${k} is missing`;
		for (const k of Object.keys(g)) if (!Object.hasOwn(w, k)) return `${at}.${k} isn't wanted`;
		for (const k of Object.keys(w)) {
			const d = difference(g[k], w[k], `${at}.${k}`);
			if (d) return d;
		}
		return null;
	}
	return Object.is(got, want) ? null : `${at}: ${JSON.stringify(got)} isn't ${JSON.stringify(want)}`;
}

function expect(what: string, got: unknown, want: unknown) {
	const d = difference(got, want);
	if (d) fail(`${what}: ${d}\n  got  ${JSON.stringify(got)}\n  want ${JSON.stringify(want)}`);
}

// --- The specs both schemas are built for.

const attr = (name: string, more: Partial<Attribute> = {}): Attribute => ({ name, description: "", file: false, ...more });
const nowhere = { filesDir: "/nowhere/files", resultFile: "/nowhere/result.json" };
const review = { name: "Pull request", states: ["approved", "changes requested"], review: true };

const specs: Record<string, Spec> = {
	"one object": {
		shape: "object",
		objects: [{ name: "Bug", many: false, attributes: [attr("title", { type: "text", description: "What is wrong" }), attr("body"), attr("severity", { type: "integer" })] }],
		...nowhere,
	},
	"a list": {
		shape: "items",
		objects: [{ name: "Ticket", many: true, minItems: 1, maxItems: 5, attributes: [attr("key", { type: "text", pattern: "^[A-Z]+-[0-9]+$" }), attr("summary")] }],
		...nowhere,
	},
	"a list without bounds": {
		shape: "items",
		objects: [{ name: "Ticket", many: true, attributes: [attr("summary", { description: "In a line" })] }],
		...nowhere,
	},
	"several objects": {
		shape: "objects",
		objects: [
			{ name: "Report", many: false, attributes: [attr("text", { type: "text" }), attr("file", { file: true, description: "The report" })] },
			{ name: "Findings", many: true, minItems: 2, attributes: [attr("title"), attr("line", { type: "integer" })] },
			{ name: "Labels", many: true, minItems: 0, maxItems: 0, attributes: [attr("name")] },
		],
		...nowhere,
	},
	"decisions only": {
		shape: "decisions",
		objects: [],
		decisions: [review, { name: "Bug", states: ["open"], review: false }],
		...nowhere,
	},
	"an object and decisions": {
		shape: "object",
		objects: [{ name: "Review", many: false, attributes: [attr("summary", { type: "text" })] }],
		decisions: [review],
		...nowhere,
	},
	"a list and decisions": {
		shape: "items",
		objects: [{ name: "Comment", many: true, maxItems: 10, attributes: [attr("body"), attr("line", { type: "integer" })] }],
		decisions: [review],
		...nowhere,
	},
	"objects and decisions": {
		shape: "objects",
		objects: [
			{ name: "Review", many: false, attributes: [attr("summary")] },
			{ name: "Comments", many: true, attributes: [attr("body")] },
		],
		decisions: [review, { name: "Ticket", states: ["done", "blocked"], review: false }],
		...nowhere,
	},
	"nested parts": {
		shape: "object",
		objects: [
			{
				name: "Release",
				many: false,
				attributes: [
					attr("notes", {
						description: "What it brings",
						attributes: [
							attr("headline", { type: "text" }),
							attr("changes", {
								many: true,
								minItems: 1,
								maxItems: 20,
								description: "Each change",
								attributes: [attr("title"), attr("author", { attributes: [attr("name"), attr("email", { type: "text", pattern: ".+@.+" })] })],
							}),
						],
					}),
					attr("version", { type: "text" }),
				],
			},
		],
		...nowhere,
	},
	"typed attributes": {
		shape: "object",
		objects: [
			{
				name: "Measurement",
				many: false,
				attributes: [
					attr("label", { type: "text", pattern: "^[a-z-]+$", description: "Its label" }),
					attr("count", { type: "integer", description: "How many" }),
					attr("ratio", { type: "number" }),
					attr("valid", { type: "boolean", description: "Whether it holds" }),
					attr("taken", { type: "datetime", description: "When" }),
					attr("report", { type: "markdown", description: "Text in Markdown. What was found" }),
					attr("raw", { description: "Anything" }),
					attr("unknown", { type: "colour" }),
				],
			},
		],
		...nowhere,
	},
	"file attributes": {
		shape: "objects",
		objects: [
			{ name: "Report", many: false, attributes: [attr("pdf", { file: true }), attr("image", { file: true, type: "text", description: "A picture" })] },
			{ name: "Attachments", many: true, attributes: [attr("file", { file: true, description: "Where it is" }), attr("parts", { many: true, attributes: [attr("file", { file: true })] })] },
		],
		...nowhere,
	},
	"many attributes without their own": {
		shape: "object",
		objects: [
			{
				name: "Tags",
				many: false,
				attributes: [
					attr("names", { many: true, description: "Each name", minItems: 1, maxItems: 3 }),
					attr("others", { many: true }),
					attr("counts", { many: true, type: "integer", maxItems: 0 }),
					attr("empty", { many: true, attributes: [] }),
				],
			},
		],
		...nowhere,
	},
	"a decision without states": {
		shape: "decisions",
		objects: [],
		decisions: [{ name: "Stuck", states: [], review: false }],
		...nowhere,
	},
	"an object given": {
		shape: "object",
		objects: [
			{
				name: "Pull request",
				many: false,
				attributes: [
					attr("url", { type: "text", description: "Where it is" }),
					attr("report", { file: true }),
					attr("ci", { attributes: [attr("url"), attr("conclusion", { type: "text" })] }),
					attr("comments"),
				],
				optional: ["url", "report", "ci"],
			},
		],
		...nowhere,
	},
	"an object given every attribute": {
		shape: "object",
		objects: [{ name: "Ticket", many: false, attributes: [attr("key", { type: "text" }), attr("summary")], optional: ["key", "summary"] }],
		...nowhere,
	},
	"an object given attributes named as no key": {
		shape: "object",
		objects: [{ name: "Pull request", many: false, attributes: [attr("CI Run"), attr("Review notes")], optional: ["CI Run"] }],
		...nowhere,
	},
	"objects, one given, and decisions": {
		shape: "objects",
		objects: [
			{ name: "Ticket", many: false, attributes: [attr("key"), attr("status", { type: "text" })], optional: ["key"] },
			{ name: "Comments", many: true, attributes: [attr("body")] },
		],
		decisions: [review],
		...nowhere,
	},
};

// --- The keys the tool gives names.

// keysOf against the cases the webapp's toolKeys is held to as well, so the
// keys the prompt names are the keys the tool takes; and a call keyed by them
// keyed by the names again.
function checkKeys() {
	const fixture = JSON.parse(readFileSync(join(worker, "testdata", "tool_keys.json"), "utf8")) as { cases: { names: string[]; keys: string[] }[] };
	if (!fixture.cases?.length) fail("testdata/tool_keys.json holds no cases");
	for (const { names, keys } of fixture.cases) expect(`the keys of ${JSON.stringify(names)}`, keysOf(names), keys);

	expect("the schema of attributes named as no key", jsonSchema(specs["an object given attributes named as no key"]), {
		type: "object",
		required: ["Review_notes"],
		properties: { CI_Run: { ...anyValue, description: '"CI Run"' }, Review_notes: { ...anyValue, description: '"Review notes"' } },
		additionalProperties: false,
	});

	// Only keys the call has: toString, which every object inherits, left out
	// stays out, and __proto__ handed in is a key like any other.
	const spec: Spec = {
		shape: "object",
		objects: [{ name: "Odd", many: false, attributes: [attr("toString"), attr("__proto__"), attr("Root cause")], optional: ["toString"] }],
		...nowhere,
	};
	const args = argsByName(spec, JSON.parse('{"__proto__": 1, "Root_cause": 2}'));
	expect("a call keyed by names, as JSON", JSON.stringify(args), '{"__proto__":1,"Root cause":2}');
	expect("a call keyed by names, its prototype", Object.getPrototypeOf(args) === Object.prototype, true);
	expect("a call keyed by names, what it left out", Object.hasOwn(args, "toString"), false);
	if (failures === 0) console.log(`ok: the tool keys names as the webapp does for ${fixture.cases.length} sets of names`);
}

// A string holding a string written as JSON is the string it holds, as many
// times over as it was written so; anything else stays as it is.
function checkUnquoted() {
	for (const [given, want] of [
		['"EXAMPLE-1"', "EXAMPLE-1"],
		[' "EXAMPLE-1"\n', "EXAMPLE-1"],
		['"\\"EXAMPLE-1\\""', "EXAMPLE-1"],
		['""', ""],
		['"a \\"quoted\\" word"', 'a "quoted" word'],
		["EXAMPLE-1", "EXAMPLE-1"],
		['"', '"'],
		['"a" and "b"', '"a" and "b"'],
		['say "hi"', 'say "hi"'],
		['{"a": "b"}', '{"a": "b"}'],
		["[1]", "[1]"],
		["3", "3"],
	] as const) {
		expect(`${JSON.stringify(given)} unquoted`, unquoted(given), want);
	}
	for (const given of [3, true, null, ['"x"'], { a: '"x"' }]) expect(`${JSON.stringify(given)} unquoted`, unquoted(given), given);
}

// --- pi's schemas against the MCP server's.

// typebox as pi has it, beside or inside the pi package, or null.
function findTypebox(): { entry: string; looked: string[] } | { entry: null; looked: string[] } {
	const pis: string[] = [];
	if (process.env.PI_PACKAGE) pis.push(process.env.PI_PACKAGE);
	pis.push(join(dirname(process.execPath), "..", "lib", "node_modules", "@earendil-works", "pi-coding-agent"));
	try {
		const root = execFileSync("npm", ["root", "-g"], { encoding: "utf8", stdio: ["ignore", "pipe", "ignore"], timeout: 20_000 }).trim();
		if (root) pis.push(join(root, "@earendil-works", "pi-coding-agent"));
	} catch {
		// No npm: the places above are all there is.
	}
	for (const pi of pis) {
		if (!existsSync(join(pi, "package.json"))) continue;
		try {
			return { entry: nodeModule.createRequire(join(pi, "package.json")).resolve("typebox"), looked: pis };
		} catch {
			// pi without typebox where it can be found; try the next.
		}
	}
	return { entry: null, looked: pis };
}

// Has `import ... from "typebox"` in submit-output.ts load the typebox found,
// which Node wouldn't find from the worker's directory on its own.
function resolveTypebox(entry: string) {
	const url = pathToFileURL(entry).href;
	const registerHooks = (nodeModule as { registerHooks?: (hooks: object) => void }).registerHooks;
	if (registerHooks) {
		registerHooks({
			resolve: (specifier: string, context: unknown, next: (s: string, c: unknown) => unknown) =>
				specifier === "typebox" ? { url, shortCircuit: true } : next(specifier, context),
		});
		return;
	}
	const hooks = `export async function resolve(s, c, next) { return s === "typebox" ? { url: ${JSON.stringify(url)}, shortCircuit: true } : next(s, c); }`;
	nodeModule.register(`data:text/javascript,${encodeURIComponent(hooks)}`);
}

async function compareSchemas() {
	const { entry, looked } = findTypebox();
	if (!entry) {
		console.log(`skipped comparing the schemas: typebox, which only pi has, isn't installed (looked for pi in ${looked.join(", ")})`);
		return;
	}
	resolveTypebox(entry);
	const { toolParameters } = (await import("../submit-output.ts")) as { toolParameters: (spec: Spec) => unknown };
	// As JSON, which leaves out typebox's marks (~kind, ~optional) and the
	// descriptions it holds as undefined.
	const asJSON = (v: unknown) => JSON.parse(JSON.stringify(v));
	for (const [name, spec] of Object.entries(specs)) {
		const pi = asJSON(toolParameters(spec));
		const d = difference(asJSON(jsonSchema(spec)), pi);
		if (d) fail(`${name}: the MCP server's schema differs from pi's at ${d}\n  pi's  ${JSON.stringify(pi)}\n  the server's ${JSON.stringify(jsonSchema(spec))}`);
	}
	// The comparison has to see a difference that matters.
	const changed = asJSON(toolParameters(specs["nested parts"]));
	changed.properties.notes.properties.changes.description = "Each one";
	if (!difference(asJSON(jsonSchema(specs["nested parts"])), changed)) fail("the schemas' comparison misses a changed description");
	console.log(`ok: the MCP server's schema is pi's for ${Object.keys(specs).length} specs (typebox from ${entry})`);
}

// --- The MCP server, driven over a pipe.

type Message = { id?: unknown; result?: Record<string, unknown>; error?: { code: number; message: string } };

// Every server started, killed at the end if a failure left it running,
// which would otherwise keep the script from ending.
const servers: ReturnType<typeof spawn>[] = [];

function start(specFile: string) {
	const child = spawn(process.execPath, [...process.execArgv, join(worker, "submit-output-mcp.ts")], {
		env: { ...process.env, FLOW_OUTPUT_SPEC: specFile },
		stdio: ["pipe", "pipe", "pipe"],
	});
	servers.push(child);
	let stderr = "";
	child.stderr.setEncoding("utf8").on("data", (d: string) => (stderr += d));
	const lines: string[] = [];
	let waiting: ((line: string) => void) | null = null;
	createInterface({ input: child.stdout }).on("line", (line) => {
		if (waiting) {
			const take = waiting;
			waiting = null;
			take(line);
		} else lines.push(line);
	});
	// Once it exited and its stdout and stderr ended, so every line it wrote
	// has been read.
	const exited = new Promise<number | null>((done) => child.on("close", (code) => done(code)));
	const write = (line: string) => child.stdin.write(`${line}\n`);
	// The next line it writes, which has to be a JSON-RPC message.
	const next = () =>
		new Promise<Message>((done, failed) => {
			const timer = setTimeout(() => {
				waiting = null;
				failed(new Error(`the server didn't answer within 5s; its stderr: ${stderr}`));
			}, 5000);
			const take = (line: string) => {
				clearTimeout(timer);
				try {
					const m = JSON.parse(line);
					if (m.jsonrpc !== "2.0") throw new Error("not JSON-RPC 2.0");
					done(m);
				} catch (err) {
					failed(new Error(`the server wrote ${JSON.stringify(line)} on stdout: ${(err as Error).message}`));
				}
			};
			const line = lines.shift();
			if (line !== undefined) take(line);
			else waiting = take;
		});
	let id = 0;
	return {
		write,
		next,
		notify: (method: string) => write(JSON.stringify({ jsonrpc: "2.0", method })),
		request: (method: string, params?: unknown, given: unknown = ++id) => {
			write(JSON.stringify({ jsonrpc: "2.0", id: given, method, ...(params === undefined ? {} : { params }) }));
			return next();
		},
		call: (args: unknown, name = "submit_output") => {
			write(JSON.stringify({ jsonrpc: "2.0", id: ++id, method: "tools/call", params: { name, arguments: args } }));
			return next();
		},
		// Ends its stdin, and says how it exited and what it wrote meanwhile.
		async close(): Promise<{ code: number | null | "still running"; left: string[]; stderr: string }> {
			child.stdin.end();
			let timer: ReturnType<typeof setTimeout> | undefined;
			const code = await Promise.race([exited, new Promise<"still running">((done) => (timer = setTimeout(() => done("still running"), 5000)))]);
			clearTimeout(timer);
			if (code === "still running") child.kill();
			return { code, left: lines, stderr };
		},
	};
}

// What a call answered: its text, as lines, and whether it is an error.
function said(m: Message) {
	const content = m.result?.content as { type: string; text: string }[] | undefined;
	return { lines: content?.map((c) => c.text).join("\n").split("\n"), isError: m.result?.isError === true };
}

async function driveServer() {
	const dir = mkdtempSync(join(tmpdir(), "output-schema-"));
	try {
		const files = join(dir, "files");
		mkdirSync(join(files, "sub"), { recursive: true });
		writeFileSync(join(files, "report.md"), "# Report\n");
		writeFileSync(join(dir, "outside.txt"), "not in the files directory\n");
		await aList(dir, files);
		await anObjectAndDecisions(dir, files);
		await anObjectGiven(dir, files);
		await namesAsNoKey(dir, files);
		await writtenTwice(dir, files);
	} finally {
		rmSync(dir, { recursive: true, force: true });
	}
}

// A list of tickets: the session as Claude Code opens it, what the tool
// takes, the problems of bad calls, and good calls writing the output.
async function aList(dir: string, files: string) {
	const spec: Spec = {
		shape: "items",
		objects: [
			{
				name: "Ticket",
				many: true,
				minItems: 1,
				maxItems: 3,
				attributes: [
					attr("key", { type: "text", pattern: "^[A-Z]+-[0-9]+$", description: "The ticket's key" }),
					attr("points", { type: "integer" }),
					attr("due", { type: "datetime" }),
					attr("done", { type: "boolean" }),
					attr("report", { file: true }),
					attr("notes", { many: true }),
					attr("steps", { many: true, attributes: [attr("text", { type: "text" })] }),
				],
			},
		],
		filesDir: files,
		resultFile: join(dir, "list.json"),
	};
	const specFile = join(dir, "list-spec.json");
	writeFileSync(specFile, JSON.stringify(spec));
	const s = start(specFile);

	const probe = await s.request("server/discover", {}, "server-discover-probe-1");
	expect("server/discover", probe, { jsonrpc: "2.0", id: "server-discover-probe-1", error: { code: -32601, message: "Method not found" } });
	const init = await s.request("initialize", { protocolVersion: "2025-06-18", capabilities: {}, clientInfo: { name: "claude-code", version: "2" } });
	expect("initialize", init.result, { protocolVersion: "2025-06-18", capabilities: { tools: {} }, serverInfo: { name: "flow-output", version: "1" } });
	s.notify("notifications/initialized");
	const tools = await s.request("tools/list", {});
	expect("tools/list", tools.result, { tools: [{ name: "submit_output", description: toolDescription, inputSchema: jsonSchema(spec) }] });

	const item = { key: "AB-1", points: 1, due: "2026-11-03", done: true, report: "report.md", notes: [], steps: [] };
	let m = await s.call({
		items: [{ key: 5, points: 1.5, done: "yes", report: "report.md", notes: "n", steps: [{ text: "a" }, {}], colour: "red" }, item, item, item],
		extra: 1,
	});
	expect("a call of the wrong shape", said(m), {
		lines: [
			`"items" must have at most 3 items`,
			`Ticket item 1 "due" is required`,
			`Ticket item 1 "key" must be text`,
			`Ticket item 1 "points" must be an integer`,
			`Ticket item 1 "done" must be true or false`,
			`Ticket item 1 "notes" must be a list`,
			`Ticket item 1 "steps" item 2 "text" is required`,
			`Ticket item 1 "colour" isn't expected; leave it out`,
			`"extra" isn't expected; leave it out`,
		],
		isError: true,
	});
	m = await s.call({ items: [] });
	expect("an empty list", said(m), { lines: [`"items" must have at least 1 item`], isError: true });
	m = await s.call("tickets");
	expect("arguments that aren't an object", said(m), { lines: ["the arguments must be a JSON object"], isError: true });

	m = await s.call({
		items: [
			{ ...item, key: "abc", due: "3 November", report: "../outside.txt" },
			{ ...item, due: "2026-11-03T09:00:00Z", report: "missing.md" },
			{ ...item, report: "sub" },
		],
	});
	expect("a call with bad files, patterns and dates", said(m), {
		lines: [
			`Ticket item 1 "report": ../outside.txt isn't in ${files}`,
			`Ticket item 2 "report": missing.md doesn't exist`,
			`Ticket item 3 "report": sub isn't a file`,
			`Ticket item 1 "key": "abc" doesn't match the regular expression ^[A-Z]+-[0-9]+$`,
			`Ticket item 1 "due" must be a date such as 2026-11-03, or a date and time in RFC 3339 such as 2026-11-03T09:00:00Z`,
		],
		isError: true,
	});
	if (existsSync(spec.resultFile)) fail("a call with problems wrote the output");

	const good = { key: "AB-12", points: 3, due: "2026-11-03T09:00:00+01:00", done: false, report: "report.md", notes: ["x", 2], steps: [{ text: "Write it" }] };
	m = await s.call({ items: [good] });
	expect("a good call", said(m), { lines: ["Output submitted. You are done; reply with one short line and stop."], isError: false });
	expect("what a good call wrote", readFileSync(spec.resultFile, "utf8"), JSON.stringify([{ ...good, report: resolve(files, "report.md") }]));
	m = await s.call({ items: [{ ...good, key: "CD-34" }, { ...good, report: join(files, "report.md") }] });
	expect("a later good call", said(m).isError, false);
	expect(
		"what a later good call wrote over it",
		readFileSync(spec.resultFile, "utf8"),
		JSON.stringify([
			{ ...good, key: "CD-34", report: resolve(files, "report.md") },
			{ ...good, report: resolve(files, "report.md") },
		]),
	);

	const { code, left, stderr } = await s.close();
	expect("how it exited when stdin ended", code, 0);
	expect("what it wrote unasked", left, []);
	if (stderr) console.log(`the server's stderr: ${stderr}`);
}

// An object and a decision on a pull request: an unknown protocol version,
// notifications, an unknown tool and method, lines that aren't requests,
// and decisions.
async function anObjectAndDecisions(dir: string, files: string) {
	const spec: Spec = {
		shape: "object",
		objects: [{ name: "Review", many: false, attributes: [attr("summary", { type: "text" })] }],
		decisions: [review],
		filesDir: files,
		resultFile: join(dir, "review.json"),
	};
	const specFile = join(dir, "review-spec.json");
	writeFileSync(specFile, JSON.stringify(spec));
	const s = start(specFile);

	const init = await s.request("initialize", { protocolVersion: "1999-01-01", capabilities: {} }, "init");
	expect("initialize with a version it doesn't speak", init, {
		jsonrpc: "2.0",
		id: "init",
		result: { protocolVersion: "2025-11-25", capabilities: { tools: {} }, serverInfo: { name: "flow-output", version: "1" } },
	});
	s.notify("notifications/initialized");
	s.notify("notifications/cancelled");
	expect("ping after notifications", await s.request("ping", undefined, 41), { jsonrpc: "2.0", id: 41, result: {} });
	expect("an unknown method", await s.request("resources/list", {}, 7), { jsonrpc: "2.0", id: 7, error: { code: -32601, message: "Method not found" } });
	s.write("{not json");
	expect("a line that isn't JSON", await s.next(), { jsonrpc: "2.0", id: null, error: { code: -32700, message: "Parse error" } });
	s.write("[1, 2]");
	expect("a line that isn't a request", await s.next(), { jsonrpc: "2.0", id: null, error: { code: -32600, message: "Invalid Request" } });
	expect("an unknown tool", said(await s.call({}, "other_tool")), { lines: [`There is no tool "other_tool"; the only one is submit_output.`], isError: true });

	expect("a call without output or decisions", said(await s.call({})), { lines: [`"output" is required`, `"decisions" is required`], isError: true });
	const m = await s.call({ output: { summary: "s", extra: 1 }, decisions: { Pull_request: { state: "merged" }, Bug: { state: "open" } } });
	expect("a call with bad decisions", said(m), {
		lines: [
			`Review "extra" isn't expected; leave it out`,
			`the decision on Pull_request (for Pull request) "state" must be one of "approved", "changes requested"`,
			`the decision on Bug isn't expected; leave it out`,
		],
		isError: true,
	});
	const decision = { state: "changes requested", instructions: "Rename it" };
	// Called by the keys models take, "Pull request" being Pull_request, and written by name.
	const good = { output: { summary: "Fine" }, decisions: { Pull_request: decision } };
	expect("a good call with decisions", said(await s.call(good)).isError, false);
	expect("what it wrote with decisions", readFileSync(spec.resultFile, "utf8"), JSON.stringify({ output: good.output, decisions: { "Pull request": decision } }));

	const { code, left } = await s.close();
	expect("how it exited when stdin ended", code, 0);
	expect("what it wrote unasked", left, []);
}

// A pull request the agent was given: what it was given it with it may
// leave out, a file and a part included, but not what it wasn't, and a
// part it hands in is whole.
async function anObjectGiven(dir: string, files: string) {
	const spec: Spec = { ...specs["an object given"], filesDir: files, resultFile: join(dir, "given.json") };
	const specFile = join(dir, "given-spec.json");
	writeFileSync(specFile, JSON.stringify(spec));
	const s = start(specFile);
	await s.request("initialize", { protocolVersion: "2025-06-18", capabilities: {} });
	s.notify("notifications/initialized");

	expect("a call leaving out what it wasn't given", said(await s.call({ url: "https://example.com/1" })), {
		lines: [`Pull request "comments" is required`],
		isError: true,
	});
	expect("a call with a part not whole", said(await s.call({ comments: "c", ci: { url: "u" } })), {
		lines: [`Pull request "ci" "conclusion" is required`],
		isError: true,
	});
	expect("a call with a bad file given", said(await s.call({ comments: "c", report: "missing.md" })), {
		lines: [`Pull request "report": missing.md doesn't exist`],
		isError: true,
	});
	expect("a call leaving out what it was given", said(await s.call({ comments: "Fix the tests" })).isError, false);
	expect("what it wrote leaving it out", readFileSync(spec.resultFile, "utf8"), JSON.stringify({ comments: "Fix the tests" }));
	const whole = { url: "https://example.com/1", report: "report.md", ci: { url: "u", conclusion: "failure" }, comments: "c" };
	expect("a call handing it in whole", said(await s.call(whole)).isError, false);
	expect("what it wrote whole", readFileSync(spec.resultFile, "utf8"), JSON.stringify({ ...whole, report: resolve(files, "report.md") }));

	const { code, left } = await s.close();
	expect("how it exited when stdin ended", code, 0);
	expect("what it wrote unasked", left, []);
}

// Objects and attributes named as no key, called by the keys models take:
// every problem, of the schema or of files, patterns and dates, names each
// key with the name it stands for, and the output is written by name.
async function namesAsNoKey(dir: string, files: string) {
	const spec: Spec = {
		shape: "objects",
		objects: [
			{
				name: "Root cause",
				many: false,
				attributes: [
					attr("Where in code", { type: "text", pattern: "^[a-z/]+\\.go:[0-9]+$" }),
					attr("Found at", { type: "datetime" }),
					attr("Log file", { file: true }),
					attr("Steps taken", { many: true, attributes: [attr("What ran", { type: "text" })] }),
				],
				optional: ["Found at"],
			},
			{ name: "Fix", many: true, attributes: [attr("url")] },
		],
		filesDir: files,
		resultFile: join(dir, "root-cause.json"),
	};
	const specFile = join(dir, "root-cause-spec.json");
	writeFileSync(specFile, JSON.stringify(spec));
	const s = start(specFile);
	await s.request("initialize", { protocolVersion: "2025-06-18", capabilities: {} });
	s.notify("notifications/initialized");

	const cause = "Root_cause (for Root cause)";
	const fix = [{ url: "https://example.com/pull/1" }];
	expect("a call of the wrong shape, by keys", said(await s.call({ Root_cause: { Where_in_code: 5, Steps_taken: [{}], "Root cause": 1 }, Fix: fix })), {
		lines: [
			`${cause} "Log_file" (for "Log file") is required`,
			`${cause} "Where_in_code" (for "Where in code") must be text`,
			`${cause} "Steps_taken" (for "Steps taken") item 1 "What_ran" (for "What ran") is required`,
			`${cause} "Root cause" isn't expected; leave it out`,
		],
		isError: true,
	});
	const steps = [{ What_ran: "go test ./..." }];
	expect(
		"a call with a bad file, pattern and date, by keys",
		said(await s.call({ Root_cause: { Where_in_code: "Main.go", Found_at: "yesterday", Log_file: "missing.log", Steps_taken: steps }, Fix: fix })),
		{
			lines: [
				`${cause} "Log_file" (for "Log file"): missing.log doesn't exist`,
				`${cause} "Where_in_code" (for "Where in code"): "Main.go" doesn't match the regular expression ^[a-z/]+\\.go:[0-9]+$`,
				`${cause} "Found_at" (for "Found at") must be a date such as 2026-11-03, or a date and time in RFC 3339 such as 2026-11-03T09:00:00Z`,
			],
			isError: true,
		},
	);
	if (existsSync(spec.resultFile)) fail("a call with problems wrote the output");
	const good = { Root_cause: { Where_in_code: "webapp/main.go:12", Log_file: "report.md", Steps_taken: steps }, Fix: fix };
	expect("a good call by keys", said(await s.call(good)).isError, false);
	expect(
		"what it wrote by name",
		readFileSync(spec.resultFile, "utf8"),
		JSON.stringify({
			"Root cause": { "Where in code": "webapp/main.go:12", "Log file": resolve(files, "report.md"), "Steps taken": [{ "What ran": "go test ./..." }] },
			Fix: fix,
		}),
	);

	const { code, left } = await s.close();
	expect("how it exited when stdin ended", code, 0);
	expect("what it wrote unasked", left, []);
}

// Values a model wrote as JSON once more, as some providers hand on an
// attribute without a type: each string an attribute holds is taken as the
// string it holds before files, patterns and dates are checked, at any
// depth, in a list, in a file's path and an object's data, and the output
// is written with them; what isn't a string, or holds none, is left be.
async function writtenTwice(dir: string, files: string) {
	const spec: Spec = {
		shape: "objects",
		objects: [
			{
				name: "Pull request",
				many: false,
				attributes: [
					attr("url"),
					attr("Ticket Id", { description: "Names a Ticket record by its key" }),
					attr("key", { type: "text", pattern: "^[A-Z]+-[0-9]+$" }),
					attr("merged", { type: "datetime" }),
					attr("report", { file: true }),
					attr("labels", { many: true }),
					attr("CI Run", { many: true, attributes: [attr("failure"), attr("checks", { type: "integer" })] }),
					attr("raw"),
				],
				optional: ["merged"],
			},
			{ name: "Note", many: false, attributes: [attr("data")] },
		],
		filesDir: files,
		resultFile: join(dir, "twice.json"),
	};
	const specFile = join(dir, "twice-spec.json");
	writeFileSync(specFile, JSON.stringify(spec));
	const s = start(specFile);
	await s.request("initialize", { protocolVersion: "2025-06-18", capabilities: {} });
	s.notify("notifications/initialized");

	const twice = (v: string) => JSON.stringify(v);
	const call = {
		Pull_request: {
			url: twice("https://example.com/acme/app/pull/1"),
			Ticket_Id: twice("EXAMPLE-1"),
			key: twice("EXAMPLE-1"),
			merged: twice("2026-11-03"),
			report: twice("report.md"),
			labels: [twice("ci"), "flaky"],
			CI_Run: [{ failure: twice("No failure: the run hasn't finished"), checks: 0 }],
			raw: { said: twice("left as it is") },
		},
		Note: { data: twice(twice("Encoded twice over")) },
	};
	expect("a call written as JSON once more", said(await s.call(call)).isError, false);
	expect(
		"what it wrote of it",
		readFileSync(spec.resultFile, "utf8"),
		JSON.stringify({
			"Pull request": {
				url: "https://example.com/acme/app/pull/1",
				"Ticket Id": "EXAMPLE-1",
				key: "EXAMPLE-1",
				merged: "2026-11-03",
				report: resolve(files, "report.md"),
				labels: ["ci", "flaky"],
				"CI Run": [{ failure: "No failure: the run hasn't finished", checks: 0 }],
				raw: { said: twice("left as it is") },
			},
			Note: { data: "Encoded twice over" },
		}),
	);
	expect(
		"a pattern a value written as JSON once more still breaks",
		said(await s.call({ ...call, Pull_request: { ...call.Pull_request, key: twice("eng 42") } })),
		{ lines: [`Pull_request (for Pull request) "key": "eng 42" doesn't match the regular expression ^[A-Z]+-[0-9]+$`], isError: true },
	);

	const { code, left } = await s.close();
	expect("how it exited when stdin ended", code, 0);
	expect("what it wrote unasked", left, []);
}

try {
	checkKeys();
	checkUnquoted();
	await compareSchemas();
	await driveServer();
	if (failures === 0) console.log("ok: the MCP server answers a session, checks calls and writes the output");
} catch (err) {
	fail((err as Error).stack ?? String(err));
} finally {
	for (const s of servers) if (s.exitCode === null && s.signalCode === null) s.kill();
}
if (failures > 0) {
	console.error(`${failures} failed`);
	process.exitCode = 1;
}
