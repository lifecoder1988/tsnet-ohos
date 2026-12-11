cmake_minimum_required(VERSION 3.5.0)
project(tsnet_ohos_napi C)

# Prevent embedding host build-machine paths into DT_RUNPATH.
set(CMAKE_SKIP_BUILD_RPATH TRUE)
set(CMAKE_BUILD_WITH_INSTALL_RPATH TRUE)
set(CMAKE_INSTALL_RPATH "$ORIGIN")

# Verify the Go shared library has been cross-compiled before building N-API.
# libtsnet_ohos.so is loaded lazily via dlopen() on the background worker thread
# so HarmonyOS app cold start pays zero 17 MB Go runtime load cost.
set(TSNET_OHOS_SO "${CMAKE_CURRENT_SOURCE_DIR}/../../../libs/${OHOS_ARCH}/libtsnet_ohos.so")
if(NOT EXISTS "${TSNET_OHOS_SO}")
    message(FATAL_ERROR "Missing ${TSNET_OHOS_SO}. Run scripts/build-ohos.ps1 (Windows) or scripts/build-ohos.sh (macOS/Linux) first.")
endif()

add_library(tsnet_ohos_napi SHARED tsnet_napi.c)
set_target_properties(tsnet_ohos_napi PROPERTIES
    C_STANDARD 11
    C_STANDARD_REQUIRED ON
    C_EXTENSIONS OFF
    C_VISIBILITY_PRESET hidden
)
target_compile_options(tsnet_ohos_napi PRIVATE
    -fvisibility=hidden
    -Wall
    -Wextra
    -Werror
    -Wno-unused-command-line-argument
    -fstack-protector-strong
    -D_FORTIFY_SOURCE=2
)
target_link_options(tsnet_ohos_napi PRIVATE
    -Wl,--exclude-libs,ALL
    -Wl,--gc-sections
    -Wl,-z,relro
    -Wl,-z,now
    -Wl,-z,noexecstack
)
target_link_libraries(tsnet_ohos_napi PRIVATE libace_napi.z.so)
