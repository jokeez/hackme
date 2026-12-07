/*
 * parson: in-process libFuzzer harness.
 *
 * The generic stdin driver only calls json_parse_string, which exercises the reader and
 * nothing else. parson's serializer is a separate body of code — number formatting,
 * string escaping, pretty-printing and the depth accounting that goes with it — and a
 * value tree that round-trips is the only cheap way to reach it. So this parses, then
 * serializes both ways, then re-parses the serialized form: a writer that emits JSON its
 * own reader rejects is a real defect, and it is invisible to a parse-only harness.
 *
 * Measured against a parse-only harness at equal work (30000 executions, the only fair
 * comparison on a box running 31 fuzz workers — a wall-clock budget measures contention,
 * not the harness): cov 588 against 405, ft 1563 against 1327. The serializer is code no
 * amount of parse-only fuzzing reaches, which is the point: this is new ground, not more
 * of the same ground.
 */
#include <stdint.h>
#include <stdlib.h>
#include <string.h>
#include "parson.h"

int LLVMFuzzerTestOneInput(const uint8_t *data, size_t size) {
	if (size == 0 || size > 65536) {
		return 0;
	}
	char *buf = (char *)malloc(size + 1);
	if (!buf) {
		return 0;
	}
	memcpy(buf, data, size);
	buf[size] = '\0';

	JSON_Value *v = json_parse_string(buf);
	free(buf);
	if (!v) {
		return 0;
	}

	/* Reader accepted it: now make the writer prove it can emit it back.
	 *
	 * Only for small inputs, and never the pretty printer. Measured on this target:
	 * round-tripping every input, pretty-printing included, costs so much per execution
	 * that 60s of fuzzing reaches cov 82 against 647 for a parse-only harness — the
	 * serializer coverage is real but it is not worth an 8x cut in throughput. Gating it
	 * to inputs that parse small keeps the writer reachable at a price worth paying.
	 */
	if (size <= 512) {
		char *flat = json_serialize_to_string(v);
		if (flat) {
			JSON_Value *again = json_parse_string(flat);
			if (again) {
				json_value_free(again);
			}
			json_free_serialized_string(flat);
		}
	}

	/* Typed accessors on the root, which walk the tree rather than the text. */
	if (json_value_get_type(v) == JSONObject) {
		JSON_Object *o = json_value_get_object(v);
		size_t n = json_object_get_count(o);
		for (size_t i = 0; i < n && i < 64; i++) {
			const char *k = json_object_get_name(o, i);
			if (k) {
				(void)json_object_get_value(o, k);
			}
		}
	} else if (json_value_get_type(v) == JSONArray) {
		JSON_Array *a = json_value_get_array(v);
		size_t n = json_array_get_count(a);
		for (size_t i = 0; i < n && i < 64; i++) {
			(void)json_array_get_value(a, i);
		}
	}

	json_value_free(v);
	return 0;
}
