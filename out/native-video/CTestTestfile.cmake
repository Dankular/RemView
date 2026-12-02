# CMake generated Testfile for 
# Source directory: D:/Dev Proj/RemView/native/video
# Build directory: D:/Dev Proj/RemView/out/native-video
# 
# This file includes the relevant testing commands required for 
# testing this directory and lists subdirectories to be tested as well.
if(CTEST_CONFIGURATION_TYPE MATCHES "^([Dd][Ee][Bb][Uu][Gg])$")
  add_test([=[remview_hevc_wire]=] "D:/Dev Proj/RemView/out/native-video/Debug/remview_hevc_wire_test.exe")
  set_tests_properties([=[remview_hevc_wire]=] PROPERTIES  _BACKTRACE_TRIPLES "D:/Dev Proj/RemView/native/video/CMakeLists.txt;10;add_test;D:/Dev Proj/RemView/native/video/CMakeLists.txt;0;")
elseif(CTEST_CONFIGURATION_TYPE MATCHES "^([Rr][Ee][Ll][Ee][Aa][Ss][Ee])$")
  add_test([=[remview_hevc_wire]=] "D:/Dev Proj/RemView/out/native-video/Release/remview_hevc_wire_test.exe")
  set_tests_properties([=[remview_hevc_wire]=] PROPERTIES  _BACKTRACE_TRIPLES "D:/Dev Proj/RemView/native/video/CMakeLists.txt;10;add_test;D:/Dev Proj/RemView/native/video/CMakeLists.txt;0;")
elseif(CTEST_CONFIGURATION_TYPE MATCHES "^([Mm][Ii][Nn][Ss][Ii][Zz][Ee][Rr][Ee][Ll])$")
  add_test([=[remview_hevc_wire]=] "D:/Dev Proj/RemView/out/native-video/MinSizeRel/remview_hevc_wire_test.exe")
  set_tests_properties([=[remview_hevc_wire]=] PROPERTIES  _BACKTRACE_TRIPLES "D:/Dev Proj/RemView/native/video/CMakeLists.txt;10;add_test;D:/Dev Proj/RemView/native/video/CMakeLists.txt;0;")
elseif(CTEST_CONFIGURATION_TYPE MATCHES "^([Rr][Ee][Ll][Ww][Ii][Tt][Hh][Dd][Ee][Bb][Ii][Nn][Ff][Oo])$")
  add_test([=[remview_hevc_wire]=] "D:/Dev Proj/RemView/out/native-video/RelWithDebInfo/remview_hevc_wire_test.exe")
  set_tests_properties([=[remview_hevc_wire]=] PROPERTIES  _BACKTRACE_TRIPLES "D:/Dev Proj/RemView/native/video/CMakeLists.txt;10;add_test;D:/Dev Proj/RemView/native/video/CMakeLists.txt;0;")
else()
  add_test([=[remview_hevc_wire]=] NOT_AVAILABLE)
endif()
