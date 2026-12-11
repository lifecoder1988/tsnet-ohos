#include "napi/native_api.h"

#include <pthread.h>
#include <stdbool.h>
#include <stddef.h>
#include <stdlib.h>
#include <string.h>

extern char* tsnet_start(char* cfgJSON);
extern char* tsnet_status(void);
extern char* tsnet_notify_network_change(void);
extern char* tsnet_pause(void);
extern char* tsnet_resume(void);
extern char* tsnet_clear_state(void);
extern char* tsnet_clear_state_dir(char* stateDir);
extern char* tsnet_stop(void);
extern void tsnet_free_string(char* ptr);

#define TSNET_MAX_ARG_BYTES (1024u * 1024u) /* 1 MiB */
#define TSNET_MAX_INFLIGHT_CALLS 8u

typedef char* (*NoArgFn)(void);
typedef char* (*OneArgFn)(char*);

typedef struct WorkItem {
  napi_deferred deferred;
  napi_threadsafe_function tsfn;
  NoArgFn no_arg_fn;
  OneArgFn one_arg_fn;
  char* arg;
  size_t arg_len;
  char* result;
  size_t result_len;
  bool failed;
} WorkItem;

static pthread_mutex_t g_inflight_mu = PTHREAD_MUTEX_INITIALIZER;
static unsigned int g_inflight_count = 0;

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

/*
 * Run each blocking Go CGO call on a dedicated bounded detached pthread rather
 * than HarmonyOS's shared 4-thread libuv pool. This prevents 45s tsnet.Up()
 * calls from starving host I/O / triggering APP_FREEZE, while still letting
 * stop()/pause() execute immediately to cancel an in-flight start().
 */
static void* run_work_thread(void* arg_ptr) {
  WorkItem* item = (WorkItem*)arg_ptr;
  char* raw = NULL;
  if (item->one_arg_fn != NULL) {
    raw = item->one_arg_fn(item->arg != NULL ? item->arg : (char*)"");
  } else if (item->no_arg_fn != NULL) {
    raw = item->no_arg_fn();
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
    tsnet_free_string(raw);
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
    NoArgFn no_arg_fn,
    OneArgFn one_arg_fn,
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
  item->no_arg_fn = no_arg_fn;
  item->one_arg_fn = one_arg_fn;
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
  return enqueue_work(env, "tsnet_start", NULL, tsnet_start, cfg_json, cfg_len);
}

static napi_value napi_status_fn(napi_env env, napi_callback_info info) {
  (void)info;
  return enqueue_work(env, "tsnet_status", tsnet_status, NULL, NULL, 0);
}

static napi_value napi_notify_network_change(napi_env env, napi_callback_info info) {
  (void)info;
  return enqueue_work(env, "tsnet_notify_network_change", tsnet_notify_network_change, NULL, NULL, 0);
}

static napi_value napi_pause(napi_env env, napi_callback_info info) {
  (void)info;
  return enqueue_work(env, "tsnet_pause", tsnet_pause, NULL, NULL, 0);
}

static napi_value napi_resume(napi_env env, napi_callback_info info) {
  (void)info;
  return enqueue_work(env, "tsnet_resume", tsnet_resume, NULL, NULL, 0);
}

static napi_value napi_clear_state(napi_env env, napi_callback_info info) {
  char* state_dir = NULL;
  size_t dir_len = 0;
  const char* err_msg = NULL;
  if (!read_string_arg(env, info, true, &state_dir, &dir_len, &err_msg)) {
    return rejected_promise(env, err_msg);
  }
  if (state_dir != NULL) {
    return enqueue_work(env, "tsnet_clear_state_dir", NULL, tsnet_clear_state_dir, state_dir, dir_len);
  }
  return enqueue_work(env, "tsnet_clear_state", tsnet_clear_state, NULL, NULL, 0);
}

static napi_value napi_stop(napi_env env, napi_callback_info info) {
  (void)info;
  return enqueue_work(env, "tsnet_stop", tsnet_stop, NULL, NULL, 0);
}

static napi_value init_module(napi_env env, napi_value exports) {
  napi_property_descriptor desc[] = {
      {"start", NULL, napi_start, NULL, NULL, NULL, napi_default, NULL},
      {"status", NULL, napi_status_fn, NULL, NULL, NULL, napi_default, NULL},
      {"notifyNetworkChange", NULL, napi_notify_network_change, NULL, NULL, NULL, napi_default, NULL},
      {"pause", NULL, napi_pause, NULL, NULL, NULL, napi_default, NULL},
      {"resume", NULL, napi_resume, NULL, NULL, NULL, napi_default, NULL},
      {"clearState", NULL, napi_clear_state, NULL, NULL, NULL, napi_default, NULL},
      {"stop", NULL, napi_stop, NULL, NULL, NULL, napi_default, NULL},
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
