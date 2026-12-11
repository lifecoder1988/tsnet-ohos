#include "napi/native_api.h"

#include <dlfcn.h>
#include <pthread.h>
#include <stdbool.h>
#include <stddef.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#define TSNET_MAX_ARG_BYTES (1024u * 1024u) /* 1 MiB */
#define TSNET_MAX_INFLIGHT_CALLS 16u
#define TSNET_EVENT_QUEUE_CAPACITY 64u

typedef char* (*NoArgFn)(void);
typedef char* (*OneArgFn)(char*);
typedef void (*FreeStringFn)(char*);
typedef void (*EventCbFn)(const char*);
typedef void (*SetEventCbFn)(EventCbFn);

typedef enum OpKind {
  OP_START = 0,
  OP_STATUS,
  OP_NOTIFY_NETWORK_CHANGE,
  OP_PAUSE,
  OP_RESUME,
  OP_FETCH,
  OP_OPEN_FORWARD,
  OP_CLOSE_FORWARD,
  OP_CLEAR_STATE,
  OP_CLEAR_STATE_DIR,
  OP_STOP
} OpKind;

typedef struct CoreSymbols {
  void* handle;
  OneArgFn start;
  NoArgFn status;
  NoArgFn notify_network_change;
  NoArgFn pause;
  NoArgFn resume;
  OneArgFn fetch;
  OneArgFn open_forward;
  OneArgFn close_forward;
  NoArgFn clear_state;
  OneArgFn clear_state_dir;
  NoArgFn stop;
  FreeStringFn free_string;
  SetEventCbFn set_event_callback;
  bool loaded;
  char load_err[256];
} CoreSymbols;

typedef struct WorkItem {
  OpKind op;
  napi_deferred deferred;
  napi_threadsafe_function tsfn;
  char* arg;
  size_t arg_len;
  char* result;
  size_t result_len;
  bool failed;
} WorkItem;

static pthread_mutex_t g_core_mu = PTHREAD_MUTEX_INITIALIZER;
static CoreSymbols g_core = {0};

static pthread_mutex_t g_inflight_mu = PTHREAD_MUTEX_INITIALIZER;
static unsigned int g_inflight_count = 0;

static pthread_mutex_t g_event_mu = PTHREAD_MUTEX_INITIALIZER;
static napi_threadsafe_function g_event_tsfn = NULL;

static void secure_zero(void* ptr, size_t len) {
  if (ptr == NULL || len == 0) {
    return;
  }
  volatile unsigned char* p = (volatile unsigned char*)ptr;
  while (len-- > 0) {
    *p++ = 0;
  }
}

static void free_work_item(WorkItem* item) {
  if (item == NULL) {
    return;
  }
  if (item->arg != NULL) {
    secure_zero(item->arg, item->arg_len);
    free(item->arg);
    item->arg = NULL;
    item->arg_len = 0;
  }
  if (item->result != NULL) {
    secure_zero(item->result, item->result_len);
    free(item->result);
    item->result = NULL;
    item->result_len = 0;
  }
  free(item);
}

static bool acquire_inflight_slot(void) {
  pthread_mutex_lock(&g_inflight_mu);
  if (g_inflight_count >= TSNET_MAX_INFLIGHT_CALLS) {
    pthread_mutex_unlock(&g_inflight_mu);
    return false;
  }
  g_inflight_count++;
  pthread_mutex_unlock(&g_inflight_mu);
  return true;
}

static void release_inflight_slot(void) {
  pthread_mutex_lock(&g_inflight_mu);
  if (g_inflight_count > 0) {
    g_inflight_count--;
  }
  pthread_mutex_unlock(&g_inflight_mu);
}

/*
 * Native push-event trampoline invoked from Go's IPN watcher goroutine.
 * Dispatches non-blockingly into the registered ArkTS TSFN so Go can never
 * deadlock against the UI thread.
 */
static void on_native_event(const char* event_json) {
  if (event_json == NULL) {
    return;
  }
  pthread_mutex_lock(&g_event_mu);
  napi_threadsafe_function tsfn = g_event_tsfn;
  if (tsfn == NULL) {
    pthread_mutex_unlock(&g_event_mu);
    return;
  }
  size_t len = strlen(event_json);
  char* copy = (char*)malloc(len + 1);
  if (copy == NULL) {
    pthread_mutex_unlock(&g_event_mu);
    return;
  }
  memcpy(copy, event_json, len + 1);
  napi_status st = napi_call_threadsafe_function(tsfn, copy, napi_tsfn_nonblocking);
  pthread_mutex_unlock(&g_event_mu);
  if (st != napi_ok) {
    free(copy);
  }
}

static void deliver_event_on_js_thread(napi_env env, napi_value js_cb, void* context, void* data) {
  (void)context;
  char* event_json = (char*)data;
  if (event_json == NULL) {
    return;
  }
  if (env != NULL && js_cb != NULL) {
    napi_value undef = NULL;
    napi_value arg = NULL;
    if (napi_get_undefined(env, &undef) == napi_ok &&
        napi_create_string_utf8(env, event_json, strlen(event_json), &arg) == napi_ok) {
      napi_value ignored = NULL;
      (void)napi_call_function(env, undef, js_cb, 1, &arg, &ignored);
    }
  }
  free(event_json);
}

/*
 * Lazily dlopen("libtsnet_ohos.so") on the background worker thread so importing
 * @tsnet/ohos incurs zero 17 MB Go runtime load cost during HarmonyOS app cold start.
 */
static bool ensure_core_loaded(void) {
  pthread_mutex_lock(&g_core_mu);
  if (g_core.loaded) {
    pthread_mutex_unlock(&g_core_mu);
    return true;
  }

  void* h = dlopen("libtsnet_ohos.so", RTLD_NOW | RTLD_LOCAL);
  if (h == NULL) {
    const char* err = dlerror();
    snprintf(g_core.load_err, sizeof(g_core.load_err), "dlopen libtsnet_ohos.so failed: %s", err ? err : "unknown");
    pthread_mutex_unlock(&g_core_mu);
    return false;
  }

  g_core.handle = h;
  g_core.start = (OneArgFn)dlsym(h, "tsnet_start");
  g_core.status = (NoArgFn)dlsym(h, "tsnet_status");
  g_core.notify_network_change = (NoArgFn)dlsym(h, "tsnet_notify_network_change");
  g_core.pause = (NoArgFn)dlsym(h, "tsnet_pause");
  g_core.resume = (NoArgFn)dlsym(h, "tsnet_resume");
  g_core.fetch = (OneArgFn)dlsym(h, "tsnet_fetch");
  g_core.open_forward = (OneArgFn)dlsym(h, "tsnet_open_forward");
  g_core.close_forward = (OneArgFn)dlsym(h, "tsnet_close_forward");
  g_core.clear_state = (NoArgFn)dlsym(h, "tsnet_clear_state");
  g_core.clear_state_dir = (OneArgFn)dlsym(h, "tsnet_clear_state_dir");
  g_core.stop = (NoArgFn)dlsym(h, "tsnet_stop");
  g_core.free_string = (FreeStringFn)dlsym(h, "tsnet_free_string");
  g_core.set_event_callback = (SetEventCbFn)dlsym(h, "tsnet_set_event_callback");

  if (!g_core.start || !g_core.status || !g_core.notify_network_change || !g_core.pause ||
      !g_core.resume || !g_core.fetch || !g_core.open_forward || !g_core.close_forward ||
      !g_core.clear_state || !g_core.clear_state_dir || !g_core.stop || !g_core.free_string ||
      !g_core.set_event_callback) {
    snprintf(g_core.load_err, sizeof(g_core.load_err), "libtsnet_ohos.so missing required tsnet_* exports");
    pthread_mutex_unlock(&g_core_mu);
    return false;
  }

  g_core.loaded = true;
  SetEventCbFn set_cb = g_core.set_event_callback;
  pthread_mutex_unlock(&g_core_mu);

  /* If ArkTS already registered an event callback before first start(), hook it now. */
  pthread_mutex_lock(&g_event_mu);
  bool has_listener = (g_event_tsfn != NULL);
  pthread_mutex_unlock(&g_event_mu);
  if (has_listener && set_cb != NULL) {
    set_cb(on_native_event);
  }
  return true;
}

static napi_value make_js_error(napi_env env, const char* msg) {
  napi_value err_msg = NULL;
  napi_value err_obj = NULL;
  const char* text = (msg != NULL && msg[0] != '\0') ? msg : "native tsnet error";
  if (napi_create_string_utf8(env, text, NAPI_AUTO_LENGTH, &err_msg) != napi_ok) {
    return NULL;
  }
  if (napi_create_error(env, NULL, err_msg, &err_obj) != napi_ok) {
    return NULL;
  }
  return err_obj;
}

static napi_value rejected_promise(napi_env env, const char* msg) {
  napi_deferred deferred = NULL;
  napi_value promise = NULL;
  if (napi_create_promise(env, &deferred, &promise) != napi_ok) {
    napi_throw_error(env, NULL, msg);
    return NULL;
  }
  napi_value err_obj = make_js_error(env, msg);
  if (err_obj != NULL) {
    napi_reject_deferred(env, deferred, err_obj);
  }
  return promise;
}

static void complete_on_js_thread(napi_env env, napi_value js_cb, void* context, void* data) {
  (void)js_cb;
  (void)context;
  WorkItem* item = (WorkItem*)data;
  if (item == NULL) {
    return;
  }
  if (env != NULL && item->deferred != NULL) {
    if (!item->failed && item->result != NULL) {
      napi_value payload = NULL;
      if (napi_create_string_utf8(env, item->result, item->result_len, &payload) == napi_ok) {
        napi_resolve_deferred(env, item->deferred, payload);
      } else {
        napi_value err_obj = make_js_error(env, "failed to allocate UTF-8 response string");
        if (err_obj != NULL) {
          napi_reject_deferred(env, item->deferred, err_obj);
        }
      }
    } else {
      const char* err_text =
          (item->result != NULL && item->result[0] != '\0') ? item->result : "native tsnet core returned null";
      napi_value err_obj = make_js_error(env, err_text);
      if (err_obj != NULL) {
        napi_reject_deferred(env, item->deferred, err_obj);
      }
    }
  }
  free_work_item(item);
}

static void* run_work_thread(void* arg_ptr) {
  WorkItem* item = (WorkItem*)arg_ptr;
  char* raw = NULL;

  /* Fast-path status/stop/pause before Go core is even loaded to preserve zero cold-start cost. */
  pthread_mutex_lock(&g_core_mu);
  bool already_loaded = g_core.loaded;
  pthread_mutex_unlock(&g_core_mu);

  if (!already_loaded && (item->op == OP_STATUS || item->op == OP_STOP || item->op == OP_PAUSE)) {
    const char* stopped_json = "{\"ok\":true,\"data\":{\"state\":\"stopped\"}}";
    size_t len = strlen(stopped_json);
    char* copy = (char*)malloc(len + 1);
    if (copy != NULL) {
      memcpy(copy, stopped_json, len + 1);
      item->result = copy;
      item->result_len = len;
    } else {
      item->failed = true;
    }
  } else if (!ensure_core_loaded()) {
    item->failed = true;
    size_t len = strlen(g_core.load_err);
    char* copy = (char*)malloc(len + 1);
    if (copy != NULL) {
      memcpy(copy, g_core.load_err, len + 1);
      item->result = copy;
      item->result_len = len;
    }
  } else {
    char* arg = item->arg != NULL ? item->arg : (char*)"";
    switch (item->op) {
      case OP_START:
        raw = g_core.start(arg);
        break;
      case OP_STATUS:
        raw = g_core.status();
        break;
      case OP_NOTIFY_NETWORK_CHANGE:
        raw = g_core.notify_network_change();
        break;
      case OP_PAUSE:
        raw = g_core.pause();
        break;
      case OP_RESUME:
        raw = g_core.resume();
        break;
      case OP_FETCH:
        raw = g_core.fetch(arg);
        break;
      case OP_OPEN_FORWARD:
        raw = g_core.open_forward(arg);
        break;
      case OP_CLOSE_FORWARD:
        raw = g_core.close_forward(arg);
        break;
      case OP_CLEAR_STATE:
        raw = g_core.clear_state();
        break;
      case OP_CLEAR_STATE_DIR:
        raw = g_core.clear_state_dir(arg);
        break;
      case OP_STOP:
        raw = g_core.stop();
        break;
    }

    if (raw == NULL) {
      item->failed = true;
    } else {
      size_t len = strlen(raw);
      char* copy = (char*)malloc(len + 1);
      if (copy == NULL) {
        item->failed = true;
      } else {
        memcpy(copy, raw, len + 1);
        item->result = copy;
        item->result_len = len;
      }
      secure_zero(raw, len);
      g_core.free_string(raw);
    }
  }

  napi_threadsafe_function tsfn = item->tsfn;
  napi_status call_st = napi_call_threadsafe_function(tsfn, item, napi_tsfn_blocking);
  napi_release_threadsafe_function(tsfn, napi_tsfn_release);
  if (call_st != napi_ok) {
    free_work_item(item);
  }
  release_inflight_slot();
  return NULL;
}

static bool read_string_arg(
    napi_env env,
    napi_callback_info info,
    bool optional,
    char** out_buf,
    size_t* out_len,
    const char** err_msg
) {
  *out_buf = NULL;
  *out_len = 0;

  size_t argc = 1;
  napi_value argv[1] = {NULL};
  if (napi_get_cb_info(env, info, &argc, argv, NULL, NULL) != napi_ok) {
    *err_msg = "failed to read callback arguments";
    return false;
  }
  if (argc < 1) {
    if (optional) {
      return true;
    }
    *err_msg = "missing required string argument";
    return false;
  }

  napi_valuetype vtype = napi_undefined;
  if (napi_typeof(env, argv[0], &vtype) != napi_ok) {
    *err_msg = "failed to inspect argument type";
    return false;
  }
  if (optional && (vtype == napi_undefined || vtype == napi_null)) {
    return true;
  }
  if (vtype != napi_string) {
    *err_msg = "expected a string argument";
    return false;
  }

  size_t len = 0;
  if (napi_get_value_string_utf8(env, argv[0], NULL, 0, &len) != napi_ok) {
    *err_msg = "failed to measure UTF-8 string argument";
    return false;
  }
  if (len > TSNET_MAX_ARG_BYTES) {
    *err_msg = "string argument exceeds 1 MiB limit";
    return false;
  }

  char* buf = (char*)malloc(len + 1);
  if (buf == NULL) {
    *err_msg = "out of memory allocating string argument";
    return false;
  }
  size_t copied = 0;
  if (napi_get_value_string_utf8(env, argv[0], buf, len + 1, &copied) != napi_ok) {
    free(buf);
    *err_msg = "failed to read UTF-8 string argument";
    return false;
  }
  buf[copied] = '\0';
  if (memchr(buf, '\0', copied) != NULL) {
    secure_zero(buf, copied);
    free(buf);
    *err_msg = "string argument must not contain embedded NUL bytes";
    return false;
  }

  *out_buf = buf;
  *out_len = copied;
  return true;
}

static napi_value enqueue_work(
    napi_env env,
    const char* resource_name,
    OpKind op,
    char* arg,
    size_t arg_len
) {
  if (!acquire_inflight_slot()) {
    secure_zero(arg, arg_len);
    free(arg);
    return rejected_promise(env, "too many concurrent native tsnet calls");
  }

  WorkItem* item = (WorkItem*)calloc(1, sizeof(WorkItem));
  if (item == NULL) {
    release_inflight_slot();
    secure_zero(arg, arg_len);
    free(arg);
    return rejected_promise(env, "out of memory allocating work item");
  }
  item->op = op;
  item->arg = arg;
  item->arg_len = arg_len;

  napi_value promise = NULL;
  if (napi_create_promise(env, &item->deferred, &promise) != napi_ok) {
    release_inflight_slot();
    free_work_item(item);
    napi_throw_error(env, NULL, "failed to create promise");
    return NULL;
  }

  napi_value res_name = NULL;
  if (napi_create_string_utf8(env, resource_name, NAPI_AUTO_LENGTH, &res_name) != napi_ok) {
    release_inflight_slot();
    napi_value err_obj = make_js_error(env, "failed to create TSFN resource name");
    if (err_obj != NULL) {
      napi_reject_deferred(env, item->deferred, err_obj);
    }
    free_work_item(item);
    return promise;
  }

  if (napi_create_threadsafe_function(
          env,
          NULL,
          NULL,
          res_name,
          1,
          1,
          NULL,
          NULL,
          NULL,
          complete_on_js_thread,
          &item->tsfn) != napi_ok) {
    release_inflight_slot();
    napi_value err_obj = make_js_error(env, "failed to create threadsafe function");
    if (err_obj != NULL) {
      napi_reject_deferred(env, item->deferred, err_obj);
    }
    free_work_item(item);
    return promise;
  }

  pthread_attr_t attr;
  if (pthread_attr_init(&attr) != 0) {
    release_inflight_slot();
    napi_release_threadsafe_function(item->tsfn, napi_tsfn_abort);
    napi_value err_obj = make_js_error(env, "failed to init worker thread attributes");
    if (err_obj != NULL) {
      napi_reject_deferred(env, item->deferred, err_obj);
    }
    free_work_item(item);
    return promise;
  }
  pthread_attr_setdetachstate(&attr, PTHREAD_CREATE_DETACHED);
  pthread_t tid;
  int rc = pthread_create(&tid, &attr, run_work_thread, item);
  pthread_attr_destroy(&attr);
  if (rc != 0) {
    release_inflight_slot();
    napi_release_threadsafe_function(item->tsfn, napi_tsfn_abort);
    napi_value err_obj = make_js_error(env, "failed to spawn native tsnet worker thread");
    if (err_obj != NULL) {
      napi_reject_deferred(env, item->deferred, err_obj);
    }
    free_work_item(item);
    return promise;
  }

  return promise;
}

static napi_value napi_start(napi_env env, napi_callback_info info) {
  char* cfg_json = NULL;
  size_t cfg_len = 0;
  const char* err_msg = NULL;
  if (!read_string_arg(env, info, false, &cfg_json, &cfg_len, &err_msg)) {
    return rejected_promise(env, err_msg);
  }
  return enqueue_work(env, "tsnet_start", OP_START, cfg_json, cfg_len);
}

static napi_value napi_status_fn(napi_env env, napi_callback_info info) {
  (void)info;
  return enqueue_work(env, "tsnet_status", OP_STATUS, NULL, 0);
}

static napi_value napi_notify_network_change(napi_env env, napi_callback_info info) {
  (void)info;
  return enqueue_work(env, "tsnet_notify_network_change", OP_NOTIFY_NETWORK_CHANGE, NULL, 0);
}

static napi_value napi_pause(napi_env env, napi_callback_info info) {
  (void)info;
  return enqueue_work(env, "tsnet_pause", OP_PAUSE, NULL, 0);
}

static napi_value napi_resume(napi_env env, napi_callback_info info) {
  (void)info;
  return enqueue_work(env, "tsnet_resume", OP_RESUME, NULL, 0);
}

static napi_value napi_fetch(napi_env env, napi_callback_info info) {
  char* req_json = NULL;
  size_t req_len = 0;
  const char* err_msg = NULL;
  if (!read_string_arg(env, info, false, &req_json, &req_len, &err_msg)) {
    return rejected_promise(env, err_msg);
  }
  return enqueue_work(env, "tsnet_fetch", OP_FETCH, req_json, req_len);
}

static napi_value napi_open_forward(napi_env env, napi_callback_info info) {
  char* target = NULL;
  size_t target_len = 0;
  const char* err_msg = NULL;
  if (!read_string_arg(env, info, false, &target, &target_len, &err_msg)) {
    return rejected_promise(env, err_msg);
  }
  return enqueue_work(env, "tsnet_open_forward", OP_OPEN_FORWARD, target, target_len);
}

static napi_value napi_close_forward(napi_env env, napi_callback_info info) {
  char* fwd_id = NULL;
  size_t id_len = 0;
  const char* err_msg = NULL;
  if (!read_string_arg(env, info, false, &fwd_id, &id_len, &err_msg)) {
    return rejected_promise(env, err_msg);
  }
  return enqueue_work(env, "tsnet_close_forward", OP_CLOSE_FORWARD, fwd_id, id_len);
}

static napi_value napi_clear_state(napi_env env, napi_callback_info info) {
  char* state_dir = NULL;
  size_t dir_len = 0;
  const char* err_msg = NULL;
  if (!read_string_arg(env, info, true, &state_dir, &dir_len, &err_msg)) {
    return rejected_promise(env, err_msg);
  }
  if (state_dir != NULL) {
    return enqueue_work(env, "tsnet_clear_state_dir", OP_CLEAR_STATE_DIR, state_dir, dir_len);
  }
  return enqueue_work(env, "tsnet_clear_state", OP_CLEAR_STATE, NULL, 0);
}

static napi_value napi_stop(napi_env env, napi_callback_info info) {
  (void)info;
  return enqueue_work(env, "tsnet_stop", OP_STOP, NULL, 0);
}

static napi_value napi_set_event_callback(napi_env env, napi_callback_info info) {
  size_t argc = 1;
  napi_value argv[1] = {NULL};
  if (napi_get_cb_info(env, info, &argc, argv, NULL, NULL) != napi_ok) {
    napi_throw_error(env, NULL, "failed to read setEventCallback arguments");
    return NULL;
  }

  napi_threadsafe_function new_tsfn = NULL;
  if (argc >= 1 && argv[0] != NULL) {
    napi_valuetype vtype = napi_undefined;
    if (napi_typeof(env, argv[0], &vtype) != napi_ok) {
      napi_throw_error(env, NULL, "failed to inspect callback type");
      return NULL;
    }
    if (vtype == napi_function) {
      napi_value res_name = NULL;
      if (napi_create_string_utf8(env, "tsnet_event_stream", NAPI_AUTO_LENGTH, &res_name) != napi_ok ||
          napi_create_threadsafe_function(
              env,
              argv[0],
              NULL,
              res_name,
              TSNET_EVENT_QUEUE_CAPACITY,
              1,
              NULL,
              NULL,
              NULL,
              deliver_event_on_js_thread,
              &new_tsfn) != napi_ok) {
        napi_throw_error(env, NULL, "failed to create event stream threadsafe function");
        return NULL;
      }
      /* Unref so an idle event listener does not keep the JS event loop alive on exit. */
      (void)napi_unref_threadsafe_function(env, new_tsfn);
    } else if (vtype != napi_null && vtype != napi_undefined) {
      napi_throw_type_error(env, NULL, "setEventCallback expects a function or null");
      return NULL;
    }
  }

  pthread_mutex_lock(&g_event_mu);
  napi_threadsafe_function old_tsfn = g_event_tsfn;
  g_event_tsfn = new_tsfn;
  pthread_mutex_unlock(&g_event_mu);

  pthread_mutex_lock(&g_core_mu);
  SetEventCbFn set_cb = g_core.loaded ? g_core.set_event_callback : NULL;
  pthread_mutex_unlock(&g_core_mu);
  if (set_cb != NULL) {
    set_cb(new_tsfn != NULL ? on_native_event : NULL);
  }

  if (old_tsfn != NULL) {
    (void)napi_release_threadsafe_function(old_tsfn, napi_tsfn_release);
  }

  napi_value undef = NULL;
  (void)napi_get_undefined(env, &undef);
  return undef;
}

static napi_value init_module(napi_env env, napi_value exports) {
  napi_property_descriptor desc[] = {
      {"start", NULL, napi_start, NULL, NULL, NULL, napi_default, NULL},
      {"status", NULL, napi_status_fn, NULL, NULL, NULL, napi_default, NULL},
      {"notifyNetworkChange", NULL, napi_notify_network_change, NULL, NULL, NULL, napi_default, NULL},
      {"pause", NULL, napi_pause, NULL, NULL, NULL, napi_default, NULL},
      {"resume", NULL, napi_resume, NULL, NULL, NULL, napi_default, NULL},
      {"fetch", NULL, napi_fetch, NULL, NULL, NULL, napi_default, NULL},
      {"openForward", NULL, napi_open_forward, NULL, NULL, NULL, napi_default, NULL},
      {"closeForward", NULL, napi_close_forward, NULL, NULL, NULL, napi_default, NULL},
      {"clearState", NULL, napi_clear_state, NULL, NULL, NULL, napi_default, NULL},
      {"stop", NULL, napi_stop, NULL, NULL, NULL, napi_default, NULL},
      {"setEventCallback", NULL, napi_set_event_callback, NULL, NULL, NULL, napi_default, NULL},
  };
  napi_define_properties(env, exports, sizeof(desc) / sizeof(desc[0]), desc);
  return exports;
}

static napi_module g_tsnet_ohos_module = {
    1,
    0,
    NULL,
    init_module,
    "tsnet_ohos_napi",
    NULL,
    {NULL},
};

__attribute__((constructor, visibility("default")))
void register_tsnet_ohos_module(void) {
  napi_module_register(&g_tsnet_ohos_module);
}
