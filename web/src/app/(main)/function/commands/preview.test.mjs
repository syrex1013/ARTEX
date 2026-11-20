import { toolInput, toolOutput, toolPreview } from "./preview.ts";
import assert from "node:assert/strict";
import test from "node:test";

test("command previews preserve Bash and compact JSON", () => {
  assert.equal(toolInput('{"command":"printf \\"a\\n b\\""}'), 'printf "a\n b"');
  assert.equal(toolPreview('{"args":[1,{"ok":true}]}'), '{"args":[1,{"ok":true}]}');
  assert.equal(toolPreview("line one\nline two"), "line one line two");
  assert.equal(toolPreview("{"), "{");
  assert.equal(toolPreview(""), "");
  assert.equal(toolPreview('[1,{"ok":true}]'), '[1,{"ok":true}]');
  assert.equal(toolOutput('{"command":"keep wrapper","ok":true}'), '{\n  "command": "keep wrapper",\n  "ok": true\n}');
  assert.equal(toolOutput("failed\nrecorded output"), "failed\nrecorded output");
  assert.equal(toolOutput(""), "");
});
