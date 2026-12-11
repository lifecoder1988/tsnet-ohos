#include <pthread.h>
#include <stdarg.h>
#include <stdio.h>
#include <stdlib.h>
#include <hilog/log.h>

typedef void (*tsnet_event_cb_t)(const char *event_json);

static pthread_mutex_t g_event_cb_mu = PTHREAD_MUTEX_INITIALIZER;
static tsnet_event_cb_t g_event_cb = NULL;

/*
 * Pure-C string deallocator exported by libtsnet_ohos.so (no Go cgo round-trip).
 */
__attribute__((visibility("default")))
void tsnet_free_string(char *ptr) {
  free(ptr);
}

/*
 * Registers or clears the C callback that receives asynchronous JSON push events
 * (state_changed, auth_url, peers_updated, health_changed) from Go.
 */
__attribute__((visibility("default")))
void tsnet_set_event_callback(tsnet_event_cb_t cb) {
  pthread_mutex_lock(&g_event_cb_mu);
  g_event_cb = cb;
  pthread_mutex_unlock(&g_event_cb_mu);
}

__attribute__((visibility("hidden")))
void ohos_dispatch_event_json(const char *event_json) {
  if (event_json == NULL) {
    return;
  }
  pthread_mutex_lock(&g_event_cb_mu);
  tsnet_event_cb_t cb = g_event_cb;
  pthread_mutex_unlock(&g_event_cb_mu);
  if (cb != NULL) {
    cb(event_json);
  }
}

static LogLevel map_prio(int prio) {
  if (prio <= 3) return LOG_DEBUG;
  if (prio == 4) return LOG_INFO;
  if (prio == 5) return LOG_WARN;
  if (prio == 6) return LOG_ERROR;
  return LOG_FATAL;
}

/*
 * All runtime and Go logs default to %{private}s so HarmonyOS HiLog automatically
 * redacts payloads in release logs and prevents leaking credentials or topology.
 */
__attribute__((visibility("hidden")))
void ohos_hilog_write_private(int level, const char *tag, const char *msg) {
  const char *t = (tag && tag[0]) ? tag : "TsnetOhos";
  const char *m = msg ? msg : "";
  OH_LOG_Print(LOG_APP, map_prio(level), 0x7500, t, "%{private}s", m);
}

__attribute__((visibility("hidden")))
int __android_log_write(int prio, const char *tag, const char *text) {
  ohos_hilog_write_private(prio, tag, text);
  return 0;
}

__attribute__((visibility("hidden")))
int __android_log_vprint(int prio, const char *tag, const char *fmt, va_list ap) {
  char buf[1024];
  vsnprintf(buf, sizeof(buf), fmt ? fmt : "", ap);
  ohos_hilog_write_private(prio, tag, buf);
  return 0;
}

__attribute__((visibility("hidden")))
int __android_log_print(int prio, const char *tag, const char *fmt, ...) {
  va_list ap;
  va_start(ap, fmt);
  int rc = __android_log_vprint(prio, tag, fmt, ap);
  va_end(ap);
  return rc;
}
