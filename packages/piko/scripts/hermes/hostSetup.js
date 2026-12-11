// What a host on Hermes loads before anything imports @parallelworks/ui or
// @parallelworks/piko, in this order: each polyfill needs the ones above it,
// and @parallelworks/ui builds formatters when it loads. NumberFormat is forced
// because Hermes' own ignores compact notation and unit display.
import '@formatjs/intl-locale/polyfill.js'
import '@formatjs/intl-pluralrules/polyfill-force.js'
import '@formatjs/intl-pluralrules/locale-data/en.js'
import '@formatjs/intl-pluralrules/locale-data/es.js'
import '@formatjs/intl-pluralrules/locale-data/ja.js'
import '@formatjs/intl-pluralrules/locale-data/ko.js'
import '@formatjs/intl-pluralrules/locale-data/zh.js'
import '@formatjs/intl-numberformat/polyfill-force.js'
import '@formatjs/intl-numberformat/locale-data/en.js'
import '@formatjs/intl-numberformat/locale-data/es.js'
import '@formatjs/intl-numberformat/locale-data/ja.js'
import '@formatjs/intl-numberformat/locale-data/ko.js'
import '@formatjs/intl-numberformat/locale-data/zh.js'
import '@formatjs/intl-listformat/polyfill-force.js'
import '@formatjs/intl-listformat/locale-data/en.js'
import '@formatjs/intl-listformat/locale-data/es.js'
import '@formatjs/intl-listformat/locale-data/ja.js'
import '@formatjs/intl-listformat/locale-data/ko.js'
import '@formatjs/intl-listformat/locale-data/zh.js'
