cmake_minimum_required(VERSION 3.5.0)
project(tsnet_ohos_napi)

set(TSNET_OHOS_SO "${CMAKE_CURRENT_SOURCE_DIR}/../../../libs/${OHOS_ARCH}/libtsnet_ohos.so")
if(NOT EXISTS "${TSNET_OHOS_SO}")
    message(FATAL_ERROR "Missing ${TSNET_OHOS_SO}. Run scripts/build-ohos.ps1 (Windows) or scripts/build-ohos.sh (macOS/Linux) first.")
endif()

add_library(tsnet_ohos SHARED IMPORTED)
set_target_properties(tsnet_ohos PROPERTIES
    IMPORTED_LOCATION "${TSNET_OHOS_SO}"
)

add_library(tsnet_ohos_napi SHARED tsnet_napi.cpp)
target_compile_features(tsnet_ohos_napi PRIVATE cxx_std_17)
target_link_libraries(tsnet_ohos_napi PUBLIC libace_napi.z.so tsnet_ohos)
