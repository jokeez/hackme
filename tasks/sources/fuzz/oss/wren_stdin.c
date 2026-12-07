// Hunt driver for wren-lang/wren · wrenInterpret VM.
//
// The input is still handed to wrenInterpret unchanged, so every seed and every
// preserved crash input from earlier campaigns still means exactly what it meant
// before. Everything below is added AFTER that call, in the same VM, which is why
// it can only widen coverage and never invalidate a repro.
//
// The previous driver stopped at wrenInterpret with a default configuration. That
// left most of the embedding surface untouched: with no writeFn and no errorFn the
// VM's own reporting paths are never entered, nothing ever reaches the slot API or
// the call machinery, and the garbage collector only ever ran incidentally.
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include "wren.h"

// Swallow output instead of writing to stdout: a fuzz driver that prints is slower
// and, under afl-showmap, noisier. Touch the bytes so the compiler keeps the walk.
static unsigned long g_sink;

static void onWrite(WrenVM *vm, const char *text) {
    (void)vm;
    if (!text) return;
    for (const char *p = text; *p; p++) g_sink += (unsigned char)*p;
}

static void onError(WrenVM *vm, WrenErrorType type, const char *module,
                    int line, const char *message) {
    (void)vm;
    g_sink += (unsigned long)type + (unsigned long)line;
    if (module) g_sink += (unsigned char)module[0];
    if (message) {
        for (const char *p = message; *p; p++) g_sink += (unsigned char)*p;
    }
}

int main(void) {
    static char buf[65537];
    size_t n = fread(buf, 1, 65536, stdin);
    if (n == 0) {
        return 0;
    }
    buf[n] = '\0';
    WrenConfiguration config;
    wrenInitConfiguration(&config);
    config.writeFn = onWrite;
    config.errorFn = onError;
    WrenVM *vm = wrenNewVM(&config);
    if (!vm) {
        return 0;
    }

    WrenInterpretResult res = wrenInterpret(vm, "fuzz", buf);

    if (res == WREN_RESULT_SUCCESS) {
        // Walk whatever the script actually defined. wrenHasVariable must be guarded
        // by wrenHasModule: looking up a variable in a module that does not exist is
        // an abort in wren, not an error return.
        if (wrenHasModule(vm, "fuzz")) {
            static const char *const names[] = { "main", "run", "Fuzz", "a", "x" };
            for (unsigned i = 0; i < sizeof(names) / sizeof(names[0]); i++) {
                if (!wrenHasVariable(vm, "fuzz", names[i])) continue;
                wrenEnsureSlots(vm, 1);
                wrenGetVariable(vm, "fuzz", names[i], 0);
                // Reading the slot back exercises the type dispatch and, for strings
                // and lists, the accessors that an embedder would really call.
                switch (wrenGetSlotType(vm, 0)) {
                    case WREN_TYPE_BOOL:   g_sink += wrenGetSlotBool(vm, 0); break;
                    case WREN_TYPE_NUM:    g_sink += (unsigned long)wrenGetSlotDouble(vm, 0); break;
                    case WREN_TYPE_STRING: {
                        int len = 0;
                        const char *s = wrenGetSlotBytes(vm, 0, &len);
                        for (int k = 0; s && k < len && k < 4096; k++) g_sink += (unsigned char)s[k];
                        break;
                    }
                    case WREN_TYPE_LIST: {
                        int count = wrenGetListCount(vm, 0);
                        if (count > 64) count = 64;
                        wrenEnsureSlots(vm, 2);
                        for (int k = 0; k < count; k++) {
                            wrenGetListElement(vm, 0, k, 1);
                            g_sink += (unsigned long)wrenGetSlotType(vm, 1);
                        }
                        break;
                    }
                    case WREN_TYPE_MAP: {
                        g_sink += (unsigned long)wrenGetMapCount(vm, 0);
                        break;
                    }
                    default: break;
                }
            }
        }

        // A second interpret in the same VM reaches module reuse and the resolution
        // path for an already-loaded module, which a single call never touches.
        (void)wrenInterpret(vm, "fuzz", "1");
    }

    // The collector is a large part of this VM and was only ever entered by accident
    // before, when a script happened to allocate past the heap threshold.
    wrenCollectGarbage(vm);

    wrenFreeVM(vm);
    return (int)(g_sink & 0);
}
