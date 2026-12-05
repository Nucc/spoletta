// Makes an agent hand in what it generates through the submit_output tool,
// whose parameters are the interface of the process's output objects: pi
// checks every call against them and gives the agent the error to fix, and
// the arguments of the call that passes are the run's output. The worker
// loads it for a run that generates objects, describing them in the JSON
// file FLOW_OUTPUT_SPEC names.
//
// What the spec holds, how each object is handed in and what is checked of
// it beyond the parameters (files, patterns, dates), and how a string the
// model wrote as JSON once more is taken, is in output-spec.ts, which Claude
// Code's MCP server for the same tool (submit-output-mcp.ts) shares; the
// parameters are built here with typebox, and there as the same schema in
// plain JSON Schema. The import names output-spec.ts with its
// extension, which jiti, loading this for pi, resolves as it is, and which
// Node needs when it loads it stripping the types, as the worker's
// scripts/output-schema.ts does.
//
// The parameters are keyed by names models take (keysOf): Anthropic's take
// only letters, digits, _, . and -, at most 64, so an object or attribute
// named "Root cause" is Root_cause in the call, with its name in its
// description, and the call's arguments are keyed by the names again
// (argsByName) before anything reads them; the problems sent back name both.

import { readFileSync, writeFileSync } from "node:fs";
import type { ExtensionAPI } from "@earendil-works/pi-coding-agent";
import { Type, type TSchema } from "typebox";
import { argsByName, fileProblems, keysOf, named, output, toolDescription, typeProblems } from "./output-spec.ts";
import type { Attribute, Bounds, Decision, OutputObject, Spec } from "./output-spec.ts";

const fieldsSchema = (attributes: Attribute[], options: { description?: string; optional?: string[] } = {}): TSchema => {
	const keys = keysOf(attributes.map((a) => a.name));
	return Type.Object(
		Object.fromEntries(
			attributes.map((a, i) => {
				const schema = attributeSchema(a, keys[i]);
				return [keys[i], options.optional?.includes(a.name) ? Type.Optional(schema) : schema];
			}),
		),
		{ description: options.description, additionalProperties: false },
	);
};

const bounds = (b: Bounds): Bounds => ({
	...(b.minItems ? { minItems: b.minItems } : {}),
	...(b.maxItems !== undefined ? { maxItems: b.maxItems } : {}),
});

// A value of no type of its own, and what refers to records, as
// output-spec.ts's anyValue and refValue write them.
const anyValue = (description?: string): TSchema =>
	Type.Union(
		[Type.String(), Type.Number(), Type.Boolean(), Type.Array(Type.Any()), Type.Object({}, { additionalProperties: true })],
		{ description },
	);

const refValue = (description?: string): TSchema => Type.Union([Type.String(), Type.Array(Type.String())], { description });

function attributeSchema(a: Attribute, key: string): TSchema {
	const description = named(a.name, key, a.description);
	if (a.file) return Type.String({ description });
	if (a.attributes?.length) {
		return a.many
			? Type.Array(fieldsSchema(a.attributes), { description, ...bounds(a) })
			: fieldsSchema(a.attributes, { description });
	}
	if (a.ref) return a.many ? Type.Array(Type.String(), { description, ...bounds(a) }) : refValue(description);
	if (a.many) return Type.Array(anyValue(), { description, ...bounds(a) });
	switch (a.type) {
		case "text":
		case "markdown":
		case "datetime":
			return Type.String({ description });
		case "integer":
			return Type.Integer({ description });
		case "number":
			return Type.Number({ description });
		case "boolean":
			return Type.Boolean({ description });
	}
	return anyValue(description);
}

const objectSchema = (o: OutputObject) => fieldsSchema(o.attributes, { optional: o.optional });

const listSchema = (o: OutputObject) => Type.Array(objectSchema(o), bounds(o));

const partSchema = (o: OutputObject, key: string): TSchema => {
	const description = named(o.name, key);
	const schema = o.many ? listSchema(o) : objectSchema(o);
	return description ? { ...schema, description } : schema;
};

const decisionSchema = (d: Decision, key: string): TSchema =>
	Type.Object(
		{
			state: Type.Union(
				d.states.map((s) => Type.Literal(s)),
				{ description: `The state you decide ${JSON.stringify(d.name)} is in` },
			),
			instructions: Type.Optional(
				Type.String({ description: "What the process taking it in that state is to do, such as what to change" }),
			),
		},
		{ additionalProperties: false, description: named(d.name, key) },
	);

const decisionsSchema = (ds: Decision[]): TSchema => {
	const keys = keysOf(ds.map((d) => d.name));
	return Type.Object(Object.fromEntries(ds.map((d, i) => [keys[i], decisionSchema(d, keys[i])])), {
		additionalProperties: false,
	});
};

// The output alone, as the webapp reads it: under output it needn't be an
// object, so a single list is the array itself.
function outputSchema(spec: Spec): TSchema {
	return spec.shape === "items" ? listSchema(spec.objects[0]) : parameters(spec);
}

// Exported for scripts/output-schema.ts, which checks that output-spec.ts's
// jsonSchema builds the same; pi takes only the default export.
export function toolParameters(spec: Spec): TSchema {
	if (!spec.decisions?.length) return parameters(spec);
	if (spec.shape === "decisions") {
		return Type.Object({ decisions: decisionsSchema(spec.decisions) }, { additionalProperties: false });
	}
	return Type.Object({ output: outputSchema(spec), decisions: decisionsSchema(spec.decisions) }, { additionalProperties: false });
}

function parameters(spec: Spec): TSchema {
	const [first] = spec.objects;
	switch (spec.shape) {
		case "object":
			return objectSchema(first);
		case "items":
			return Type.Object({ items: listSchema(first) }, { additionalProperties: false });
		default: {
			const keys = keysOf(spec.objects.map((o) => o.name));
			return Type.Object(Object.fromEntries(spec.objects.map((o, i) => [keys[i], partSchema(o, keys[i])])), {
				additionalProperties: false,
			});
		}
	}
}

export default function (pi: ExtensionAPI) {
	const specFile = process.env.FLOW_OUTPUT_SPEC;
	if (!specFile) return;
	const spec: Spec = JSON.parse(readFileSync(specFile, "utf8"));

	pi.registerTool({
		name: "submit_output",
		label: "Submit output",
		description: toolDescription,
		promptSnippet: "Hand in the objects you generate; the only way to give your result",
		promptGuidelines: [
			"Give your result only by calling submit_output; text you write as a reply is not your result.",
			"If submit_output reports a problem, fix it and call submit_output again.",
		],
		parameters: toolParameters(spec),
		async execute(_toolCallId, params) {
			const args = argsByName(spec, params as Record<string, unknown>);
			const problems = [...fileProblems(spec, args), ...typeProblems(spec, args)];
			if (problems.length > 0) throw new Error(problems.join("\n"));
			writeFileSync(spec.resultFile, JSON.stringify(output(spec, args)));
			return {
				content: [{ type: "text", text: "Output submitted." }],
				details: undefined,
				terminate: true,
			};
		},
	});
}
