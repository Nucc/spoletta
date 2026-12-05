// The interface of what an agent's process generates, as the JSON file
// FLOW_OUTPUT_SPEC names describes it, and what is checked of what the agent
// hands in for it: shared by pi's extension (submit-output.ts), which builds
// its tool's parameters with typebox, and the MCP server Claude Code gets the
// same tool from (submit-output-mcp.ts), which builds them as plain JSON
// Schema here (jsonSchema) and must build the very same schema; the worker's
// scripts/output-schema.ts checks that they do. Only node: modules are
// imported, so both pi, through jiti, and Node, stripping the types, load it
// as it is.
//
// Each object is a JSON object with its attributes, or {"data": ...} when it
// has none; a list is an array of them. An attribute that is an object of its
// own, or a part, holds a JSON object with its attributes in turn, or for a
// list an array of them. A file attribute holds the path of a file the agent
// wrote in the run's files directory. A typed attribute holds a value of its
// type: an integer, number or yes or no as the parameters say, text matching
// its pattern and a date or date and time as the call is checked, so the
// agent fixes it there; the webapp checks them all again. A string holding a
// string written as JSON, "\"EXAMPLE-1\"", is taken as the string it holds,
// EXAMPLE-1, before anything checks it (unquoted).
//
// An object the agent was given too, such as a record it moves on, need not
// be handed in whole: the attributes it was given it with are optional, and
// one it leaves out keeps the value it was given, which the webapp fills in.
// Only the object's own attributes are: a part handed in is handed in whole.
//
// An agent deciding the state of objects hands in its output under output,
// next to decisions: for each object it decides on, the state, one of those
// listed, and maybe instructions for the process taking it in that state.
// Deciding only on objects it reviews, it hands in only decisions.
//
// The parameters are keyed by names models take (keysOf): Anthropic's refuse
// a tool whose keys have anything but letters, digits, _, . and -, or more
// than 64 of them, and a board's objects, attributes and decisions may be
// named anything, such as "Root cause". Each key's description names what it
// stands for when it differs, the prompt names both (the webapp's toolKeys
// and keyFor, which mirror keysOf and keyFor here), and so does every problem
// the tool sends back, so an agent knows which key to send. The call is keyed
// by the names again (argsByName) before anything else reads it, so the
// checks here, the output written and the webapp all go by names.

import { realpathSync, statSync } from "node:fs";
import { isAbsolute, relative, resolve } from "node:path";

// How many items a list holds: at least minItems, and at most maxItems if given.
export type Bounds = { minItems?: number; maxItems?: number };

// With attributes of its own, it holds a JSON object of them, or for many
// an array of such objects; without, any JSON value, or for many an array.
export type Attribute = Bounds & {
	name: string;
	description: string;
	file: boolean;
	// What it holds, if typed: text, markdown, integer, number, boolean or
	// datetime; for text, maybe a pattern, anchored, that the whole of it
	// matches. Markdown is text, its description saying to write Markdown;
	// no contentMediaType, which not every model's provider takes.
	type?: string;
	pattern?: string;
	// Whether it refers to another struct's records, holding the value one
	// goes by, or a list of them.
	ref?: boolean;
	many?: boolean;
	attributes?: Attribute[];
};
export type OutputObject = Bounds & {
	name: string;
	many: boolean;
	attributes: Attribute[];
	// The attributes the agent was given it with, which it may leave out to
	// keep the values it was given; none for an object it must hand in whole.
	optional?: string[];
};

// An object whose state the agent decides; one it reviews keeps what it holds.
export type Decision = { name: string; states: string[]; review: boolean };

export type Spec = {
	// "object": one object, the arguments are its attributes. "items": one
	// list, under "items" since tool arguments must be an object. "objects":
	// several, each under its name. "decisions": none, only decisions.
	shape: "object" | "items" | "objects" | "decisions";
	objects: OutputObject[];
	decisions?: Decision[];
	// Where the agent writes files; file attributes must point inside it.
	filesDir: string;
	// Where the output goes once a call passes.
	resultFile: string;
};

// The keys the parameters give the names of siblings, in order: each name
// with what models don't take in a key made _, code point by code point, cut
// to 64, "field" if that leaves nothing, and numbered _2, _3, … apart from
// the keys before it. The webapp's toolKeys is the same rule, naming the keys
// in the prompt; testdata/tool_keys.json holds both to it.
export function keysOf(names: string[]): string[] {
	const taken = new Set<string>();
	return names.map((name) => {
		// With u, by code point, as Go's regexp replaces by rune.
		const base = name.replace(/[^a-zA-Z0-9_.-]/gu, "_").slice(0, 64) || "field";
		let key = base;
		for (let n = 2; taken.has(key); n++) key = `${base.slice(0, 64 - String(n).length - 1)}_${n}`;
		taken.add(key);
		return key;
	});
}

// The description of what a key stands for, naming it when the key doesn't.
export const named = (name: string, key: string, description?: string): string | undefined =>
	key === name ? description || undefined : `${JSON.stringify(name)}${description ? `: ${description}` : ""}`;

// A key as a problem names it, with the name it stands for when it differs,
// as the webapp's keyFor names it in the prompt: "CI_Run" (for "CI Run").
export const keyFor = (name: string, key: string): string =>
	key === name ? JSON.stringify(name) : `${JSON.stringify(key)} (for ${JSON.stringify(name)})`;

// An object as a problem names it, bare as it always has, with the name it
// stands for when its key differs: Pull_request (for Pull request).
export const objectFor = (name: string, key: string): string => (key === name ? name : `${key} (for ${name})`);

// How problems name each object, in order: by its name where it is the
// arguments, the items or the output, under no key of its own; else by its
// key, with its name when that differs.
export function objectWords(spec: Spec): string[] {
	if (spec.shape !== "objects") return spec.objects.map((o) => o.name);
	const keys = keysOf(spec.objects.map((o) => o.name));
	return spec.objects.map((o, i) => objectFor(o.name, keys[i]));
}

// A JSON object keyed as keysOf keys names, keyed by the names again. Only
// its own keys are read, and the result is built from entries, so a name
// such as "toString" or "__proto__" is a key like any other.
function byName<T extends { name: string }>(
	things: T[],
	value: unknown,
	each: (thing: T, value: unknown) => unknown = (_, v) => v,
): unknown {
	if (!value || typeof value !== "object" || Array.isArray(value)) return value;
	const given = value as Record<string, unknown>;
	const keys = keysOf(things.map((t) => t.name));
	return Object.fromEntries(things.flatMap((t, i) => (Object.hasOwn(given, keys[i]) ? [[t.name, each(t, given[keys[i]])]] : [])));
}

const listOf = (value: unknown, each: (item: unknown) => unknown): unknown =>
	Array.isArray(value) ? value.map(each) : value;

// A string holding a string written as JSON, quotes and all, such as
// "\"EXAMPLE-1\"" for EXAMPLE-1, as the string it holds, however many times it
// was written so; any other value as it is. Models write the value of an
// attribute the parameters give no type, such as one referring to records,
// as JSON, and some providers hand on what the model wrote as the text it
// is, so the record it names, the pattern it matches and the path of its
// file would all be looked for with the quotes. A value meant to be wholly
// in quotes loses them, which is rarer than this.
export function unquoted(value: unknown): unknown {
	let v = value;
	while (typeof v === "string") {
		const s = v.trim();
		if (s.length < 2 || !s.startsWith('"') || !s.endsWith('"')) break;
		try {
			v = JSON.parse(s);
		} catch {
			break;
		}
	}
	return v;
}

// An attribute's value keyed by names: one of its own attributes keyed in
// turn, else what it holds, or the items of a list, unquoted.
const fieldsByName = (attributes: Attribute[], value: unknown): unknown =>
	byName(attributes, value, (a, v) => {
		if (a.attributes?.length) return a.many ? listOf(v, (item) => fieldsByName(a.attributes!, item)) : fieldsByName(a.attributes, v);
		return a.many ? listOf(v, unquoted) : unquoted(v);
	});

const objectByName = (o: OutputObject, value: unknown): unknown =>
	o.many ? listOf(value, (item) => fieldsByName(o.attributes, item)) : fieldsByName(o.attributes, value);

function paramsByName(spec: Spec, value: unknown): unknown {
	const [first] = spec.objects;
	switch (spec.shape) {
		case "object":
			return fieldsByName(first.attributes, value);
		case "items": {
			const items = (value as Record<string, unknown> | undefined)?.items;
			return { items: listOf(items, (item) => fieldsByName(first.attributes, item)) };
		}
		default:
			return byName(spec.objects, value, objectByName);
	}
}

// The call's arguments keyed by the objects', attributes' and decisions'
// names, as the rest of the tool and the webapp read them, each string an
// attribute holds that the model wrote as JSON once more unquoted. A key the
// call left out stays left out.
export function argsByName(spec: Spec, args: Record<string, unknown>): Record<string, unknown> {
	if (!spec.decisions?.length) return paramsByName(spec, args) as Record<string, unknown>;
	const decisions = byName(spec.decisions, args.decisions);
	if (spec.shape === "decisions") return { decisions };
	const output =
		spec.shape === "items"
			? listOf(args.output, (item) => fieldsByName(spec.objects[0].attributes, item))
			: paramsByName(spec, args.output);
	return { output, decisions };
}

// What the tool says it is for, the same to both agents.
export const toolDescription =
	"Hand in what you generate. Its parameters are exactly the objects you generate; call it once as your last action, and only once the work is finished.";

// The output as the webapp reads it: the object, the list, or the objects by
// name; with decisions, a JSON object of the output and the decisions.
export function output(spec: Spec, params: Record<string, unknown>): unknown {
	if (spec.decisions?.length) return params;
	return spec.shape === "items" ? params.items : params;
}

// What the call says each object holds, by object, as a list of items.
export function parts(spec: Spec, args: Record<string, unknown>): [OutputObject, unknown[]][] {
	if (spec.shape === "decisions") return [];
	let params = args;
	if (spec.decisions?.length) {
		if (spec.shape === "items") return [[spec.objects[0], args.output as unknown[]]];
		params = args.output as Record<string, unknown>;
	}
	if (spec.shape === "object") return [[spec.objects[0], [params]]];
	if (spec.shape === "items") return [[spec.objects[0], params.items as unknown[]]];
	return spec.objects.map((o) => [o, o.many ? (params[o.name] as unknown[]) : [params[o.name]]]);
}

// A date, or a date and time in RFC 3339, as the webapp takes them.
export const datetime = /^\d{4}-\d{2}-\d{2}([Tt]\d{2}:\d{2}:\d{2}(\.\d+)?([Zz]|[+-]\d{2}:\d{2}))?$/;

// The pattern as JavaScript reads it, or null if it can't: the webapp's is
// Go's, which mostly reads the same; one it can't is left to the webapp.
export function regExp(pattern: string): RegExp | null {
	try {
		return new RegExp(pattern);
	} catch {
		return null;
	}
}

// Says what is wrong with each text attribute not matching its pattern and
// each date and time not written as one, at any depth, naming each by its
// key and name.
export function typeProblems(spec: Spec, params: Record<string, unknown>): string[] {
	const problems: string[] = [];
	const check = (attributes: Attribute[], items: unknown[], at: string, many: boolean) => {
		const keys = keysOf(attributes.map((a) => a.name));
		for (const [k, a] of attributes.entries()) {
			items.forEach((item, i) => {
				const where = `${at}${many ? ` item ${i + 1}` : ""} ${keyFor(a.name, keys[k])}`;
				const value = (item as Record<string, unknown>)?.[a.name];
				if (a.attributes?.length) {
					if (value !== undefined) check(a.attributes, a.many ? (Array.isArray(value) ? value : []) : [value], where, Boolean(a.many));
					return;
				}
				if (typeof value !== "string") return;
				if (a.type === "datetime" && !datetime.test(value)) {
					problems.push(`${where} must be a date such as 2026-11-03, or a date and time in RFC 3339 such as 2026-11-03T09:00:00Z`);
				} else if (a.type === "text" && a.pattern && regExp(a.pattern)?.test(value) === false) {
					problems.push(`${where}: ${JSON.stringify(value)} doesn't match the regular expression ${a.pattern}`);
				}
			});
		}
	};
	const words = objectWords(spec);
	for (const [o, items] of parts(spec, params)) check(o.attributes, items, words[spec.objects.indexOf(o)], o.many);
	return problems;
}

// Says what is wrong with each file attribute that doesn't name a file in
// the files directory, at any depth, naming each by its key and name, and
// makes the paths of those that do absolute. One the agent left out, keeping
// the file it was given, is fine.
export function fileProblems(spec: Spec, params: Record<string, unknown>): string[] {
	const root = realpathSync(spec.filesDir);
	const problems: string[] = [];
	const check = (attributes: Attribute[], items: unknown[], at: string, many: boolean, optional: string[] = []) => {
		const keys = keysOf(attributes.map((a) => a.name));
		for (const [k, a] of attributes.entries()) {
			items.forEach((item, i) => {
				const where = `${at}${many ? ` item ${i + 1}` : ""} ${keyFor(a.name, keys[k])}`;
				const value = (item as Record<string, unknown>)?.[a.name];
				if (value === undefined && optional.includes(a.name)) return;
				if (!a.file) {
					if (a.attributes?.length && value !== undefined) {
						check(a.attributes, a.many ? (Array.isArray(value) ? value : []) : [value], where, Boolean(a.many));
					}
					return;
				}
				if (typeof value !== "string" || value === "") {
					problems.push(`${where} must be the path of a file you wrote in ${spec.filesDir}`);
					return;
				}
				const given = resolve(spec.filesDir, value);
				let path: string;
				try {
					path = realpathSync(given);
				} catch {
					problems.push(`${where}: ${value} doesn't exist`);
					return;
				}
				const rel = relative(root, path);
				if (rel === "" || rel.startsWith("..") || isAbsolute(rel)) {
					problems.push(`${where}: ${value} isn't in ${spec.filesDir}`);
				} else if (!statSync(path).isFile()) {
					problems.push(`${where}: ${value} isn't a file`);
				} else {
					(item as Record<string, unknown>)[a.name] = given;
				}
			});
		}
	};
	const words = objectWords(spec);
	for (const [o, items] of parts(spec, params)) check(o.attributes, items, words[spec.objects.indexOf(o)], o.many, o.optional);
	return problems;
}

// The tool's parameters as plain JSON Schema, the same schema, key for key,
// as submit-output.ts builds with typebox (toolParameters), each function
// here standing for the one of the same name there: every property of an
// object is required but a decision's instructions and an object's optional
// attributes, an empty description is left out, and a list's minItems is
// given only when above 0. Objects, attributes and decisions are keyed by
// keysOf, each key's description naming what it stands for when it differs
// (named); an object's optional attributes are listed by name, as given.
export type JSONSchema = { [key: string]: unknown };

const fieldsSchema = (attributes: Attribute[], options: { description?: string; optional?: string[] } = {}): JSONSchema => {
	const keys = keysOf(attributes.map((a) => a.name));
	const optional = keys.filter((_, i) => options.optional?.includes(attributes[i].name));
	return objectOf(Object.fromEntries(attributes.map((a, i) => [keys[i], attributeSchema(a, keys[i])])), optional, options.description);
};

// An object of the properties given, all of them required but those named
// optional, and nothing else, in the order typebox writes its keys.
function objectOf(properties: Record<string, JSONSchema>, optional: string[], description?: string): JSONSchema {
	const required = Object.keys(properties).filter((k) => !optional.includes(k));
	return {
		type: "object",
		...(required.length ? { required } : {}),
		properties,
		...(description ? { description } : {}),
		additionalProperties: false,
	};
}

const arrayOf = (items: JSONSchema, b: Bounds, description?: string): JSONSchema => ({
	type: "array",
	items,
	...(description ? { description } : {}),
	...(b.minItems ? { minItems: b.minItems } : {}),
	...(b.maxItems !== undefined ? { maxItems: b.maxItems } : {}),
});

const typed = (type: string, description?: string): JSONSchema => ({ type, ...(description ? { description } : {}) });

// A value of no type of its own: any JSON value but null, each kind named.
// Never the empty schema, which says nothing of how a value is written: a
// model then writes it as JSON in a string, "\"EXAMPLE-1\"" or "null", or
// puts a whole object in one attribute, and some providers hand a parameter
// without a type on as the text the model wrote.
const anyValue = (description?: string): JSONSchema => ({
	anyOf: [
		{ type: "string" },
		{ type: "number" },
		{ type: "boolean" },
		{ type: "array", items: {} },
		{ type: "object", properties: {}, additionalProperties: true },
	],
	...(description ? { description } : {}),
});

// What refers to records: the value one goes by, or a list of them.
const refValue = (description?: string): JSONSchema => ({
	anyOf: [{ type: "string" }, { type: "array", items: { type: "string" } }],
	...(description ? { description } : {}),
});

function attributeSchema(a: Attribute, key: string): JSONSchema {
	const description = named(a.name, key, a.description);
	if (a.file) return typed("string", description);
	if (a.attributes?.length) {
		return a.many ? arrayOf(fieldsSchema(a.attributes), a, description) : fieldsSchema(a.attributes, { description });
	}
	if (a.ref) return a.many ? arrayOf({ type: "string" }, a, description) : refValue(description);
	if (a.many) return arrayOf(anyValue(), a, description);
	switch (a.type) {
		case "text":
		case "markdown":
		case "datetime":
			return typed("string", description);
		case "integer":
			return typed("integer", description);
		case "number":
			return typed("number", description);
		case "boolean":
			return typed("boolean", description);
	}
	return anyValue(description);
}

const objectSchema = (o: OutputObject) => fieldsSchema(o.attributes, { optional: o.optional });

const listSchema = (o: OutputObject) => arrayOf(objectSchema(o), o);

const partSchema = (o: OutputObject, key: string): JSONSchema => {
	const description = named(o.name, key);
	const schema = o.many ? listSchema(o) : objectSchema(o);
	return description ? { ...schema, description } : schema;
};

const decisionSchema = (d: Decision, key: string): JSONSchema =>
	objectOf(
		{
			state: {
				anyOf: d.states.map((s) => ({ type: "string", const: s })),
				description: `The state you decide ${JSON.stringify(d.name)} is in`,
			},
			instructions: typed("string", "What the process taking it in that state is to do, such as what to change"),
		},
		["instructions"],
		named(d.name, key),
	);

const decisionsSchema = (ds: Decision[]): JSONSchema => {
	const keys = keysOf(ds.map((d) => d.name));
	return objectOf(Object.fromEntries(ds.map((d, i) => [keys[i], decisionSchema(d, keys[i])])), []);
};

// The output alone, as the webapp reads it: under output it needn't be an
// object, so a single list is the array itself.
function outputSchema(spec: Spec): JSONSchema {
	return spec.shape === "items" ? listSchema(spec.objects[0]) : parameters(spec);
}

export function jsonSchema(spec: Spec): JSONSchema {
	if (!spec.decisions?.length) return parameters(spec);
	if (spec.shape === "decisions") return objectOf({ decisions: decisionsSchema(spec.decisions) }, []);
	return objectOf({ output: outputSchema(spec), decisions: decisionsSchema(spec.decisions) }, []);
}

function parameters(spec: Spec): JSONSchema {
	const [first] = spec.objects;
	switch (spec.shape) {
		case "object":
			return objectSchema(first);
		case "items":
			return objectOf({ items: listSchema(first) }, []);
		default: {
			const keys = keysOf(spec.objects.map((o) => o.name));
			return objectOf(Object.fromEntries(spec.objects.map((o, i) => [keys[i], partSchema(o, keys[i])])), []);
		}
	}
}
