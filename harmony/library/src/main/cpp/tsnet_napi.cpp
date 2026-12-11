#include "napi/native_api.h"

#include <cstdlib>
#include <string>
#include <utility>

extern "C" {
char* tsnet_start(char* cfgJSON);
char* tsnet_status(void);
char* tsnet_notify_network_change(void);
char* tsnet_pause(void);
char* tsnet_resume(void);
char* tsnet_clear_state(void);
char* tsnet_stop(void);
void tsnet_free_string(char* ptr);
}

namespace {

using NoArgFn = char* (*)();
using OneArgFn = char* (*)(char*);

struct AsyncCallContext {
    napi_async_work work = nullptr;
    napi_deferred deferred = nullptr;
    NoArgFn noArgFn = nullptr;
    OneArgFn oneArgFn = nullptr;
    std::string arg;
    std::string result;
    bool failed = false;
};

bool ReadStringArg(napi_env env, napi_callback_info info, std::string& out) {
    size_t argc = 1;
    napi_value argv[1] = {nullptr};
    if (napi_get_cb_info(env, info, &argc, argv, nullptr, nullptr) != napi_ok || argc < 1) {
        return false;
    }
    size_t len = 0;
    if (napi_get_value_string_utf8(env, argv[0], nullptr, 0, &len) != napi_ok) {
        return false;
    }
    std::string buf(len + 1, '\0');
    size_t copied = 0;
    if (napi_get_value_string_utf8(env, argv[0], buf.data(), buf.size(), &copied) != napi_ok) {
        return false;
    }
    buf.resize(copied);
    out = std::move(buf);
    return true;
}

void ExecuteAsync(napi_env /*env*/, void* data) {
    auto* ctx = static_cast<AsyncCallContext*>(data);
    char* raw = nullptr;
    if (ctx->oneArgFn != nullptr) {
        raw = ctx->oneArgFn(const_cast<char*>(ctx->arg.c_str()));
    } else if (ctx->noArgFn != nullptr) {
        raw = ctx->noArgFn();
    }
    if (raw == nullptr) {
        ctx->failed = true;
        ctx->result = R"({"ok":false,"error":"native tsnet core returned null"})";
        return;
    }
    ctx->result.assign(raw);
    tsnet_free_string(raw);
}

void CompleteAsync(napi_env env, napi_status status, void* data) {
    auto* ctx = static_cast<AsyncCallContext*>(data);
    napi_value payload = nullptr;
    napi_create_string_utf8(env, ctx->result.c_str(), ctx->result.size(), &payload);
    if (status == napi_ok && !ctx->failed) {
        napi_resolve_deferred(env, ctx->deferred, payload);
    } else {
        napi_reject_deferred(env, ctx->deferred, payload);
    }
    napi_delete_async_work(env, ctx->work);
    delete ctx;
}

napi_value EnqueueAsync(
    napi_env env,
    const char* resourceName,
    NoArgFn noArgFn,
    OneArgFn oneArgFn,
    std::string arg
) {
    napi_value promise = nullptr;
    auto* ctx = new AsyncCallContext();
    ctx->noArgFn = noArgFn;
    ctx->oneArgFn = oneArgFn;
    ctx->arg = std::move(arg);

    if (napi_create_promise(env, &ctx->deferred, &promise) != napi_ok) {
        delete ctx;
        return nullptr;
    }
    napi_value workName = nullptr;
    napi_create_string_utf8(env, resourceName, NAPI_AUTO_LENGTH, &workName);
    if (napi_create_async_work(env, nullptr, workName, ExecuteAsync, CompleteAsync, ctx, &ctx->work) != napi_ok) {
        delete ctx;
        return nullptr;
    }
    if (napi_queue_async_work(env, ctx->work) != napi_ok) {
        napi_delete_async_work(env, ctx->work);
        delete ctx;
        return nullptr;
    }
    return promise;
}

napi_value NapiStart(napi_env env, napi_callback_info info) {
    std::string cfgJson;
    if (!ReadStringArg(env, info, cfgJson)) {
        napi_throw_type_error(env, nullptr, "start requires a JSON config string");
        return nullptr;
    }
    return EnqueueAsync(env, "tsnet_start", nullptr, tsnet_start, std::move(cfgJson));
}

napi_value NapiStatus(napi_env env, napi_callback_info /*info*/) {
    return EnqueueAsync(env, "tsnet_status", tsnet_status, nullptr, {});
}

napi_value NapiNotifyNetworkChange(napi_env env, napi_callback_info /*info*/) {
    return EnqueueAsync(env, "tsnet_notify_network_change", tsnet_notify_network_change, nullptr, {});
}

napi_value NapiPause(napi_env env, napi_callback_info /*info*/) {
    return EnqueueAsync(env, "tsnet_pause", tsnet_pause, nullptr, {});
}

napi_value NapiResume(napi_env env, napi_callback_info /*info*/) {
    return EnqueueAsync(env, "tsnet_resume", tsnet_resume, nullptr, {});
}

napi_value NapiClearState(napi_env env, napi_callback_info /*info*/) {
    return EnqueueAsync(env, "tsnet_clear_state", tsnet_clear_state, nullptr, {});
}

napi_value NapiStop(napi_env env, napi_callback_info /*info*/) {
    return EnqueueAsync(env, "tsnet_stop", tsnet_stop, nullptr, {});
}

napi_value Init(napi_env env, napi_value exports) {
    napi_property_descriptor desc[] = {
        {"start", nullptr, NapiStart, nullptr, nullptr, nullptr, napi_default, nullptr},
        {"status", nullptr, NapiStatus, nullptr, nullptr, nullptr, napi_default, nullptr},
        {"notifyNetworkChange", nullptr, NapiNotifyNetworkChange, nullptr, nullptr, nullptr, napi_default, nullptr},
        {"pause", nullptr, NapiPause, nullptr, nullptr, nullptr, napi_default, nullptr},
        {"resume", nullptr, NapiResume, nullptr, nullptr, nullptr, napi_default, nullptr},
        {"clearState", nullptr, NapiClearState, nullptr, nullptr, nullptr, napi_default, nullptr},
        {"stop", nullptr, NapiStop, nullptr, nullptr, nullptr, napi_default, nullptr},
    };
    napi_define_properties(env, exports, sizeof(desc) / sizeof(desc[0]), desc);
    return exports;
}

} // namespace

static napi_module tsnetOhosModule = {
    1,
    0,
    nullptr,
    Init,
    "tsnet_ohos_napi",
    nullptr,
    {nullptr},
};

extern "C" __attribute__((constructor)) void RegisterTsnetOhosModule(void) {
    napi_module_register(&tsnetOhosModule);
}
