// C side of the native renderer page (see page_cgo.go). Every call returns at once and finishes on the UI
// thread, reporting back through weftNativeDone(id, data, len, err, page).
#ifndef WEFT_NATIVE_H
#define WEFT_NATIVE_H
#include <stdint.h>

void weft_page_new(uintptr_t id, int width, int height);
void weft_page_set_size(void *page, uintptr_t id, int width, int height);
void weft_page_navigate(void *page, uintptr_t id, const char *url);
void weft_page_eval(void *page, uintptr_t id, const char *body);
void weft_page_capture(void *page, uintptr_t id, double x, double y, double w, double h, double scale);
void weft_page_close(void *page);

// For programs without a UI loop of their own (tests): runs it on the calling (main) thread until quit.
int weft_loop_init(void);
void weft_loop_run(void);
void weft_loop_quit(void);

#define WEFT_ERR_CRASHED "weft:web-process-crashed"
#endif
