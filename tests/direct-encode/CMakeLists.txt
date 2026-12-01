cmake_minimum_required(VERSION 3.16)
project(RemViewDirectEncodeTests LANGUAGES CXX)

enable_testing()
add_executable(frame_state_tests frame_state_tests.cpp)
target_compile_features(frame_state_tests PRIVATE cxx_std_17)
target_include_directories(frame_state_tests PRIVATE
    "${CMAKE_CURRENT_SOURCE_DIR}/../../Virtual Display Driver (HDR)/MttVDD")

foreach(test_name IN ITEMS admission accepted busy delayed stale)
    add_test(NAME "direct_encode_${test_name}" COMMAND frame_state_tests "${test_name}")
endforeach()
