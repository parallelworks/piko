// A minimal React Native-like host for the Hermes VM: it evaluates the files
// it is given in one runtime, then drains microtasks and the prelude's timers.
#include <hermes/hermes.h>
#include <jsi/jsi.h>

#include <fstream>
#include <iostream>
#include <sstream>

using namespace facebook;

static jsi::Function hostFunction(
    jsi::Runtime &rt,
    const char *name,
    unsigned params,
    jsi::HostFunctionType fn) {
  return jsi::Function::createFromHostFunction(
      rt, jsi::PropNameID::forAscii(rt, name), params, std::move(fn));
}

static std::string joined(
    jsi::Runtime &rt,
    const jsi::Value *args,
    size_t count) {
  std::string out;
  for (size_t i = 0; i < count; i++) {
    if (i) {
      out += ' ';
    }
    out += args[i].toString(rt).utf8(rt);
  }
  return out;
}

int main(int argc, char **argv) {
  if (argc < 2) {
    std::cerr << "usage: hermes-host <script.js>...\n";
    return 2;
  }
  // As React Native's bridgeless HermesInstance configures it.
  auto config = ::hermes::vm::RuntimeConfig::Builder()
                    .withMicrotaskQueue(true)
                    .build();
  auto runtime = facebook::hermes::makeHermesRuntime(config);
  auto &rt = *runtime;
  auto global = rt.global();
  global.setProperty(
      rt,
      "print",
      hostFunction(
          rt,
          "print",
          1,
          [](jsi::Runtime &rt, const jsi::Value &, const jsi::Value *args,
             size_t count) {
            std::cout << joined(rt, args, count) << std::endl;
            return jsi::Value::undefined();
          }));
  global.setProperty(
      rt,
      "nativeLoggingHook",
      hostFunction(
          rt,
          "nativeLoggingHook",
          2,
          [](jsi::Runtime &rt, const jsi::Value &, const jsi::Value *args,
             size_t count) {
            auto level = count > 1 && args[1].isNumber() ? args[1].getNumber()
                                                         : 0;
            (level >= 2 ? std::cerr : std::cout)
                << joined(rt, args, count > 0 ? 1 : 0) << std::endl;
            return jsi::Value::undefined();
          }));
  try {
    for (int i = 1; i < argc; i++) {
      std::ifstream file(argv[i], std::ios::binary);
      if (!file) {
        std::cerr << "cannot read " << argv[i] << "\n";
        return 2;
      }
      std::stringstream source;
      source << file.rdbuf();
      rt.evaluateJavaScript(
          std::make_shared<jsi::StringBuffer>(source.str()), argv[i]);
      rt.drainMicrotasks();
    }
    auto host = global.getProperty(rt, "__hermesHost");
    if (host.isObject()) {
      auto runNextTimer =
          host.asObject(rt).getPropertyAsFunction(rt, "runNextTimer");
      while (runNextTimer.call(rt).getBool()) {
        rt.drainMicrotasks();
      }
      auto failures = host.asObject(rt).getPropertyAsObject(rt, "failures")
                          .asArray(rt);
      if (failures.size(rt) > 0) {
        for (size_t i = 0; i < failures.size(rt); i++) {
          std::cerr << failures.getValueAtIndex(rt, i).toString(rt).utf8(rt)
                    << "\n";
        }
        return 1;
      }
    }
  } catch (const jsi::JSError &e) {
    std::cerr << e.getMessage() << "\n" << e.getStack() << "\n";
    return 1;
  } catch (const std::exception &e) {
    std::cerr << e.what() << "\n";
    return 1;
  }
  return 0;
}
