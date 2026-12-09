/**
 * 字幕语种识别只看文件内容，不看文件名/标题。
 *
 * 识别分两步：
 * 1. 字符脚本先分流：日文假名、韩文、阿拉伯文、希伯来文、天城文、泰文、
 *    希腊文、西里尔文、汉字各自独立判断；汉字再按繁简/粤语特征细分。
 * 2. 拉丁/西里尔字母用「目标语言候选集」做概率匹配：统计各语言高频功能词
 *    与特征字符，按词长和区分度加权后归一化为概率，取置信度最高者。
 *
 * 目标语言清单来自 TARGET_LANGUAGES，保证目标语言里的每一种语言都参与
 * 适配分析；调用方也可以传入更小的候选集（例如当前已选目标语言）。
 */

import { TARGET_LANGUAGES } from "./languages";

export interface SubtitleLanguageOptions {
  /** 参与匹配的语言 code；缺省使用全部译制/配音目标语言。 */
  candidates?: readonly string[];
}

const TARGET_LANGUAGE_CODES = TARGET_LANGUAGES.map((language) => language.code);

/**
 * 识别候选集：优先保留调用方当前选中的目标语言（区划变体会先匹配），
 * 再补齐全部目标语言，避免只选英文时把西语字幕误判成英文。
 */
export function targetLanguageCandidates(preferred: readonly string[] = []): string[] {
  return [...new Set([...preferred, ...TARGET_LANGUAGE_CODES])];
}

interface LanguageProfile {
  code: string;
  stopwords: readonly string[];
}

const LATIN_PROFILES: readonly LanguageProfile[] = [
  {
    code: "en",
    stopwords: [
      "the", "and", "to", "of", "a", "in", "is", "you", "that", "it", "for", "on",
      "with", "as", "this", "be", "are", "i", "your", "we", "they", "not", "have",
      "was", "from", "at", "or", "by", "an", "but", "if", "so", "what", "when",
      "where", "who", "how", "why", "all", "can", "will", "would", "should", "there",
      "their", "them", "he", "she", "his", "her", "its", "our", "my", "me", "do",
      "does", "did", "been", "being", "has", "had", "were", "just", "now", "then",
      "than", "too", "very", "up", "down", "out", "about", "into", "over", "after",
      "before", "because", "while", "through", "here", "some", "any", "only", "also",
      "hello", "world", "thank", "thanks", "yes", "no", "please",
    ],
  },
  {
    code: "es",
    stopwords: [
      "el", "la", "los", "las", "un", "una", "de", "del", "y", "que", "en", "por",
      "para", "con", "se", "su", "al", "lo", "como", "mas", "pero", "me", "te",
      "nos", "les", "mi", "mis", "tu", "tus", "es", "son", "fue", "era", "esta",
      "este", "estos", "estas", "quiero", "quieres", "tienes", "digo", "hola",
      "mundo", "gracias", "si", "no", "yo", "el", "ella", "nosotros", "vosotros",
      "ellos", "ellas", "usted", "ustedes", "ser", "estar", "tener", "hacer",
      "decir", "poder", "querer", "saber", "ver", "dar", "ir", "hay", "sin",
      "sobre", "entre", "hasta", "desde", "durante", "contra", "segun", "porque",
      "cuando", "donde", "quien", "muy", "todo", "todos", "toda", "tambien",
      "siempre", "nunca", "aqui", "alli", "alli", "aquel", "aquella", "esto",
      "eso", "esos", "esas",
    ],
  },
  {
    code: "fr",
    stopwords: [
      "le", "la", "les", "un", "une", "des", "de", "du", "et", "que", "qui", "en",
      "pour", "avec", "se", "sur", "pas", "je", "tu", "il", "elle", "nous", "vous",
      "ils", "elles", "ce", "cette", "est", "sont", "mais", "dans", "au", "aux",
      "plus", "bonjour", "monde", "merci", "oui", "non", "on", "etre", "avoir",
      "faire", "dire", "pouvoir", "vouloir", "savoir", "voir", "aller", "venir",
      "par", "sous", "entre", "vers", "chez", "sans", "tres", "tout", "tous",
      "toute", "toutes", "aussi", "ou", "donc", "or", "ni", "car", "quoi", "dont",
      "quand", "comment", "pourquoi", "parce", "mon", "ton", "son", "notre",
      "votre", "leur", "leurs", "moi", "toi", "lui", "notre", "votre",
    ],
  },
  {
    code: "de",
    stopwords: [
      "der", "die", "das", "den", "dem", "des", "ein", "eine", "einen", "und",
      "zu", "von", "mit", "sich", "auf", "nicht", "ist", "sind", "ich", "du", "er",
      "sie", "es", "wir", "ihr", "aber", "auch", "wie", "was", "fur", "uber",
      "hallo", "welt", "danke", "ja", "nein", "mich", "dich", "uns", "euch", "mein",
      "dein", "sein", "unser", "euer", "einem", "einer", "eines", "oder", "denn",
      "weil", "wenn", "als", "wer", "wo", "wann", "warum", "hier", "dort", "sehr",
      "kein", "keine", "aus", "bei", "nach", "vor", "unter", "zwischen", "durch",
      "gegen", "ohne", "um", "war", "waren", "bin", "bist", "haben", "hat", "hatte",
      "werden", "wird", "wurde", "kann", "konnen", "muss", "mussen", "soll",
      "wollen", "will", "mochte",
    ],
  },
  {
    code: "it",
    stopwords: [
      "il", "lo", "la", "i", "gli", "le", "un", "una", "di", "del", "e", "che",
      "in", "per", "con", "si", "su", "non", "sono", "io", "tu", "lui", "lei",
      "noi", "voi", "come", "ma", "piu", "questo", "questa", "ciao", "mondo",
      "grazie", "si", "no", "essere", "avere", "fare", "dire", "potere", "volere",
      "sapere", "vedere", "andare", "venire", "tra", "fra", "senza", "sopra",
      "sotto", "dentro", "fuori", "molto", "tutto", "tutti", "anche", "pero",
      "perche", "quando", "dove", "chi", "cosa", "questi", "queste", "quello",
      "quella", "sei", "siamo", "siete", "era", "erano", "stato", "stata",
    ],
  },
  {
    code: "pt-br",
    stopwords: [
      "o", "a", "os", "as", "um", "uma", "de", "do", "da", "e", "que", "em",
      "para", "com", "se", "nao", "voce", "eu", "ele", "ela", "nos", "como", "mas",
      "mais", "este", "esta", "sou", "foi", "ola", "mundo", "obrigado", "sim",
      "tu", "vos", "eles", "elas", "voces", "ser", "estar", "ter", "fazer", "dizer",
      "poder", "querer", "saber", "ver", "ir", "vir", "por", "sem", "sobre",
      "entre", "ate", "desde", "muito", "tudo", "todos", "tambem", "porem",
      "porque", "quando", "onde", "quem", "estes", "estas", "isso", "aquilo",
      "sao", "eram",
    ],
  },
  {
    code: "nl",
    stopwords: [
      "de", "het", "een", "en", "van", "in", "is", "dat", "op", "te", "voor",
      "met", "niet", "ik", "je", "hij", "zij", "wij", "jullie", "maar", "ook",
      "als", "wat", "dit", "deze", "hallo", "wereld", "dank", "ja", "nee", "die",
      "er", "was", "waren", "zijn", "hebben", "heeft", "had", "kan", "kunnen",
      "moet", "moeten", "wil", "willen", "zal", "zullen", "mijn", "jouw", "ons",
      "hun", "hier", "daar", "zeer", "veel", "alle", "omdat", "wanneer", "waar",
      "wie", "hoe", "waarom",
    ],
  },
  {
    code: "pl",
    stopwords: [
      "i", "w", "z", "na", "do", "to", "jest", "sie", "nie", "ze", "co", "jak",
      "dla", "od", "po", "przez", "ale", "tak", "ten", "ta", "te", "moj", "twoj",
      "czesc", "swiat", "dziekuje", "ja", "ty", "on", "ona", "ono", "my", "wy",
      "oni", "one", "byc", "miec", "robic", "mowic", "isc", "przyjsc", "bez",
      "pod", "nad", "miedzy", "lub", "czy", "bo", "poniewaz", "kiedy", "gdzie",
      "kto", "dlaczego", "tamten", "tamta", "moje", "twoje", "jego", "jej",
      "nasze", "wasze", "ich", "jestem", "jestes", "jestesmy", "jestescie", "sa",
      "byl", "byla", "bylo", "byli", "byly",
    ],
  },
  {
    code: "cs",
    stopwords: [
      "a", "v", "se", "na", "je", "to", "ze", "do", "pro", "s", "z", "o", "jak",
      "co", "ale", "tak", "ten", "ta", "te", "jsem", "jsi", "jsou", "ahoj", "svet",
      "dekuji", "ano", "ne", "ja", "ty", "on", "ona", "ono", "my", "vy", "oni",
      "ony", "byt", "mit", "delat", "rikat", "jit", "prijit", "od", "po", "pres",
      "bez", "pod", "nad", "mezi", "nebo", "protoze", "kdy", "kde", "kdo", "proc",
      "tamten", "moje", "tvoje", "jeho", "jeji", "nase", "vase", "jejich", "byl",
      "byla", "bylo", "byli", "byly",
    ],
  },
  {
    code: "da",
    stopwords: [
      "og", "i", "at", "det", "en", "et", "er", "som", "til", "af", "pa", "med",
      "for", "ikke", "jeg", "du", "han", "hun", "vi", "de", "men", "ogsa", "hej",
      "verden", "tak", "ja", "nej", "vaere", "have", "gore", "sige", "kunne",
      "ville", "vide", "se", "ga", "komme", "uden", "over", "under", "mellem",
      "gennem", "mod", "om", "eller", "fordi", "nar", "hvor", "hvem", "hvad",
      "hvordan", "hvorfor", "den", "denne", "dette", "disse", "min", "din",
      "hans", "hendes", "vores", "jeres", "deres", "var", "har", "havde", "kan",
      "skal", "skulle", "vil",
    ],
  },
  {
    code: "no",
    stopwords: [
      "og", "i", "at", "det", "en", "et", "er", "som", "til", "av", "pa", "med",
      "for", "ikke", "jeg", "du", "han", "hun", "vi", "de", "men", "ogsa", "hei",
      "verden", "takk", "ja", "nei", "vaere", "ha", "gjore", "si", "kunne",
      "ville", "vite", "se", "ga", "komme", "uten", "over", "under", "mellom",
      "gjennom", "mot", "om", "eller", "fordi", "nar", "hvor", "hvem", "hva",
      "hvordan", "hvorfor", "den", "denne", "dette", "disse", "min", "din",
      "hans", "hennes", "var", "deres", "har", "hadde", "kan", "skal", "skulle",
      "vil",
    ],
  },
  {
    code: "sv",
    stopwords: [
      "och", "i", "att", "det", "en", "ett", "ar", "som", "till", "av", "pa",
      "med", "for", "inte", "jag", "du", "han", "hon", "vi", "de", "men", "ocksa",
      "hej", "varld", "tack", "ja", "nej", "vara", "ha", "gora", "saga", "kunna",
      "vilja", "veta", "se", "ga", "komma", "utan", "over", "under", "mellan",
      "genom", "mot", "om", "eller", "eftersom", "nar", "var", "vem", "vad", "hur",
      "varfor", "den", "denna", "detta", "dessa", "min", "din", "hans", "hennes",
      "har", "hade", "kan", "kunde", "ska", "skulle", "vill", "ville",
    ],
  },
  {
    code: "fi",
    stopwords: [
      "ja", "on", "ei", "se", "etta", "oli", "ovat", "mina", "sina", "han", "me",
      "te", "he", "mutta", "kun", "niin", "kuin", "myos", "hei", "maailma",
      "kiitos", "kylla", "tehda", "sanoa", "voida", "haluta", "tietaa", "nahda",
      "menna", "tulla", "kanssa", "ilman", "yli", "alla", "valissa", "kautta",
      "vastaan", "tai", "koska", "missa", "kuka", "mita", "miten", "miksi", "tama",
      "tuo", "nama", "ne", "minun", "sinun", "hanen", "meidan", "teidan",
      "heidan", "olivat", "olen", "olet", "olemme", "olette", "eivat",
    ],
  },
  {
    code: "tr",
    stopwords: [
      "ve", "bir", "bu", "da", "de", "icin", "ile", "ama", "ne", "ben", "sen",
      "o", "biz", "siz", "onlar", "var", "yok", "gibi", "daha", "merhaba",
      "dunya", "tesekkurler", "evet", "hayir", "olmak", "yapmak", "soylemek",
      "istemek", "bilmek", "gormek", "gitmek", "gelmek", "kadar", "sonra",
      "once", "altinda", "ustunde", "arasinda", "veya", "fakat", "cunku",
      "nerede", "kim", "nasil", "neden", "su", "bunlar", "sunlar", "benim",
      "senin", "onun", "bizim", "sizin", "onlarin", "degil",
    ],
  },
  {
    code: "vi",
    stopwords: [
      "va", "la", "cua", "trong", "co", "khong", "duoc", "cho", "voi", "mot",
      "nhung", "toi", "ban", "anh", "chi", "chung", "nhu", "nay", "do", "xin",
      "chao", "the", "gioi", "cam", "on", "vang", "em", "ho", "hoac", "vi", "khi",
      "o", "tren", "duoi", "giua", "den", "tu", "rat", "cung", "da", "se", "dang",
    ],
  },
  {
    code: "id",
    stopwords: [
      "yang", "dan", "di", "ke", "dari", "ini", "itu", "untuk", "dengan", "tidak",
      "ada", "saya", "kamu", "dia", "kami", "kita", "mereka", "akan", "sudah",
      "bisa", "karena", "tetapi", "juga", "dalam", "pada", "sebagai", "atau",
      "halo", "dunia", "terima", "kasih", "ya", "tidak", "apa", "siapa",
      "bagaimana", "mengapa", "kapan", "dimana", "ini", "itu", "tersebut",
      "adalah", "oleh", "bagi", "tentang", "antara", "setelah", "sebelum",
    ],
  },
  {
    code: "ms",
    stopwords: [
      "yang", "dan", "di", "ke", "dari", "ini", "itu", "untuk", "dengan", "tidak",
      "ada", "saya", "awak", "dia", "kami", "kita", "mereka", "akan", "sudah",
      "boleh", "kerana", "tetapi", "juga", "dalam", "pada", "sebagai", "atau",
      "helo", "dunia", "terima", "kasih", "ya", "apa", "siapa", "bagaimana",
      "mengapa", "bila", "mana", "tersebut", "adalah", "oleh", "bagi", "tentang",
      "antara", "selepas", "sebelum",
    ],
  },
  {
    code: "hu",
    stopwords: [
      "a", "az", "es", "hogy", "nem", "is", "mar", "csak", "mint", "van", "volt",
      "lesz", "egy", "ket", "ez", "azt", "aki", "ami", "mert", "vagy", "de", "meg",
      "itt", "ott", "en", "te", "o", "mi", "ti", "ok", "szia", "vilag",
      "koszonom", "igen", "nem", "vagyok", "vagy", "van", "nincs", "kell",
      "lehet", "akar", "tud", "lát", "lat", "megy", "jon", "jön", "alatt",
      "felett", "kozott", "utan", "elott", "mikor", "hol", "ki", "miert", "hogyan",
      "ezek", "azok", "enyem", "tied", "ove", "mienk", "tietek", "ovok",
    ],
  },
  {
    code: "sw",
    stopwords: [
      "na", "ya", "wa", "kwa", "ni", "la", "za", "katika", "hii", "hiyo", "yeye",
      "wewe", "sisi", "wao", "lakini", "pia", "kama", "kwamba", "hapo", "sasa",
      "moja", "mbili", "nini", "nani", "habari", "dunia", "asante", "ndiyo",
      "hapana", "mimi", "yako", "yetu", "wenu", "wao", "kutoka", "hadi", "juu",
      "chini", "kati", "baada", "kabla", "vile", "hivyo", "ambao", "ambaye",
    ],
  },
  {
    code: "uz",
    stopwords: [
      "va", "bir", "bu", "uchun", "bilan", "lekin", "yoq", "bor", "men", "sen",
      "u", "biz", "siz", "ular", "kabi", "yana", "ham", "kerak", "edi", "ekan",
      "salom", "dunyo", "rahmat", "ha", "yoq", "nima", "kim", "qanday", "nima",
      "uchun", "keyin", "oldin", "ostida", "ustida", "orasida", "yoki", "ammo",
      "chunki", "qachon", "qayerda", "nega",
    ],
  },
  {
    code: "kk",
    stopwords: [
      "jane", "men", "sen", "ol", "biz", "siz", "olar", "bir", "bul", "ushin",
      "ben", "de", "da", "bar", "joq", "kerek", "salam", "alem", "rahmet", "ia",
      "ne", "kim", "qalai", "nege", "qashan", "qaidа", "keyin", "burin", "astinda",
      "ustinde", "arasynda", "nemese", "biraq", "sebebi",
    ],
  },
];

const CYRILLIC_PROFILES: readonly LanguageProfile[] = [
  {
    code: "ru",
    stopwords: [
      "и", "в", "во", "не", "что", "он", "на", "я", "с", "со", "как", "а", "то",
      "все", "она", "так", "его", "но", "да", "ты", "к", "у", "же", "вы", "за",
      "бы", "по", "только", "ее", "мне", "было", "вот", "от", "меня", "еще",
      "нет", "о", "из", "ему", "теперь", "когда", "даже", "ну", "вдруг", "ли",
      "если", "уже", "или", "ни", "быть", "был", "него", "до", "вас", "нибудь",
      "опять", "уж", "вам", "ведь", "там", "потом", "себя", "ничего", "ей",
      "может", "они", "тут", "где", "есть", "надо", "ней", "для", "мы", "тебя",
      "их", "чем", "была", "сам", "чтоб", "без", "будто", "чего", "раз", "тоже",
      "себе", "под", "будет", "ж", "тогда", "кто", "этот", "того", "потому",
      "этого", "какой", "совсем", "ним", "здесь", "этом", "один", "почти", "мой",
      "тем", "чтобы", "нее", "сейчас", "были", "куда", "зачем", "сказать",
      "всех", "никогда", "сегодня", "можно", "при", "наконец", "два", "об",
      "другой", "хоть", "после", "над", "больше", "тот", "через", "эти", "нас",
      "про", "всего", "них", "какая", "много", "разве", "три", "эту", "моя",
      "впрочем", "хорошо", "свою", "этой", "перед", "иногда", "лучше", "чуть",
      "том", "нельзя", "такой", "им", "более", "всегда", "конечно", "всю",
      "между",
    ],
  },
  {
    code: "uk",
    stopwords: [
      "і", "й", "та", "що", "як", "не", "на", "з", "у", "до", "для", "це", "він",
      "вона", "вони", "ми", "ви", "я", "мене", "тебе", "його", "її", "але",
      "також", "дуже", "можна", "бути", "є", "був", "була", "було", "були",
      "привіт", "світ", "дякую", "так", "ні", "мій", "твій", "наш", "ваш",
      "цей", "ця", "це", "ці", "той", "та", "те", "ті", "коли", "де", "хто",
      "чому", "як", "який", "яка", "яке", "які", "після", "перед", "між", "без",
      "під", "над", "через", "проти", "тому", "щоб", "якщо", "або", "чи",
    ],
  },
  {
    code: "kk",
    stopwords: [
      "және", "мен", "сен", "ол", "біз", "сіз", "олар", "бір", "бұл", "үшін",
      "бен", "де", "да", "бар", "жоқ", "керек", "сәлем", "әлем", "рахмет", "иә",
      "не", "кім", "қалай", "неге", "қашан", "қайда", "кейін", "бұрын", "астында",
      "үстінде", "арасында", "немесе", "бірақ", "себебі",
    ],
  },
  {
    code: "uz",
    stopwords: [
      "ва", "бир", "бу", "учун", "билан", "лекин", "йўқ", "бор", "мен", "сен",
      "у", "биз", "сиз", "улар", "каби", "яна", "ҳам", "керак", "эди", "экан",
      "салом", "дунё", "раҳмат", "ҳа", "нима", "ким", "қандай", "қачон",
      "қаерда", "нега",
    ],
  },
];

const LATIN_WORD_INDEX = buildWordIndex(LATIN_PROFILES);
const CYRILLIC_WORD_INDEX = buildWordIndex(CYRILLIC_PROFILES);

function buildWordIndex(profiles: readonly LanguageProfile[]): Map<string, string[]> {
  const index = new Map<string, string[]>();
  for (const profile of profiles) {
    for (const word of new Set(profile.stopwords)) {
      const codes = index.get(word) ?? [];
      if (!codes.includes(profile.code)) codes.push(profile.code);
      index.set(word, codes);
    }
  }
  return index;
}

/** 拉丁字母特征字符：主要用于区分共享功能词较多的语言。 */
const LATIN_CHAR_HINTS: Record<string, ReadonlyArray<[RegExp, number]>> = {
  es: [
    [/[ñ¿¡]/g, 2.4],
    [/[áéíóúü]/g, 0.25],
  ],
  fr: [
    [/[çœ«»]/g, 2],
    [/[àâæéèêëîïôùûüÿ]/g, 0.3],
  ],
  de: [
    [/[ß]/g, 2.4],
    [/[äöü]/g, 0.7],
  ],
  it: [
    [/[ìòù]/g, 1.2],
    [/[àèé]/g, 0.2],
  ],
  "pt-br": [
    [/[ãõ]/g, 2.4],
    [/[ç]/g, 0.8],
    [/[âêô]/g, 0.6],
  ],
  nl: [
    [/ij/g, 1],
    [/[ë]/g, 0.6],
  ],
  pl: [
    [/[ąćęłńśźż]/g, 1.8],
  ],
  cs: [
    [/[čďěňřšťůž]/g, 1.8],
  ],
  da: [
    [/[æøå]/g, 1.3],
  ],
  no: [
    [/[æøå]/g, 1.3],
  ],
  sv: [
    [/[åäö]/g, 1.3],
  ],
  fi: [
    [/[äö]/g, 0.8],
  ],
  tr: [
    [/[ğış]/g, 1.6],
    [/[çöü]/g, 0.3],
  ],
  vi: [
    [/[ăâđêôơư]/g, 1.5],
    [/[áàảãạấầẩẫậắằẳẵặéèẻẽẹếềểễệíìỉĩịóòỏõọốồổỗộớờởỡợúùủũụứừửữựýỳỷỹỵ]/g, 0.5],
  ],
  hu: [
    [/[őű]/g, 2.4],
    [/[áéíóöúü]/g, 0.45],
  ],
  uz: [
    [/o[ʻ‘]/g, 2.4],
    [/g[ʻ‘]/g, 2.4],
  ],
  kk: [
    [/[äğñöüı]/g, 1.2],
  ],
};

const CYRILLIC_CHAR_HINTS: Record<string, ReadonlyArray<[RegExp, number]>> = {
  uk: [
    [/[їєґ]/g, 3],
    // 哈萨克语也使用 і；单个 і 不能把整段文本判成乌克兰语。
    [/[і]/g, 0.3],
  ],
  kk: [
    [/[әғқңөұүһ]/g, 3],
    [/[і]/g, 0.2],
  ],
  uz: [
    [/[ў]/g, 3],
    [/[қғҳ]/g, 1.2],
  ],
  ru: [
    [/[ыэёъ]/g, 0.5],
  ],
};

// 强粤语特征字不会出现在标准书面中文里；係/咁/乜 等弱特征在繁体书面语中
// 也可能出现（如「關係」），需要多个同时命中才判粤语。
const STRONG_CANTONESE_MARKERS = new Set("唔嘅咗喺佢哋冇睇攞畀噉嗰嚟㗎".split(""));
const WEAK_CANTONESE_MARKERS = new Set("咁乜嘢係喇囉".split(""));
const TRADITIONAL_MARKERS = new Set(
  "這裡個們說國會來對時為與學產發經過還進種樣麼嗎呢著於後東車馬長門風飛龍雲電話語讀寫聽買賣開關見覺讓從無數體點兒幾張頭實應該現場邊間問題難道".split(""),
);
const SIMPLIFIED_MARKERS = new Set(
  "这里个们说国会来对时为与学产发经过还进种样么吗呢着于后东车马长门风飞龙云电话语读写听买卖开关见觉让从无数体点儿几张头实应该现场边间问题难道".split(""),
);

const SCRIPT_PATTERNS = {
  kana: /[\p{Script=Hiragana}\p{Script=Katakana}]/gu,
  hangul: /\p{Script=Hangul}/gu,
  arabic: /\p{Script=Arabic}/gu,
  hebrew: /\p{Script=Hebrew}/gu,
  devanagari: /\p{Script=Devanagari}/gu,
  thai: /\p{Script=Thai}/gu,
  greek: /\p{Script=Greek}/gu,
  cyrillic: /\p{Script=Cyrillic}/gu,
  han: /\p{Script=Han}/gu,
  latin: /\p{Script=Latin}/gu,
} as const;

type ScriptKey = keyof typeof SCRIPT_PATTERNS;

function countScript(text: string, key: ScriptKey): number {
  return [...text.matchAll(SCRIPT_PATTERNS[key])].length;
}

function normalizeForWords(text: string): string {
  return text
    .toLowerCase()
    .replace(/đ/g, "d")
    .replace(/ł/g, "l")
    .replace(/ø/g, "o")
    .replace(/æ/g, "ae")
    .replace(/œ/g, "oe")
    .replace(/ß/g, "ss")
    .replace(/ı/g, "i")
    .normalize("NFD")
    .replace(/[\u0300-\u036f]/g, "");
}

function tokensOf(text: string): string[] {
  return normalizeForWords(text).match(/\p{L}+/gu) ?? [];
}

function tokenWeight(token: string): number {
  if (token.length <= 1) return 0.2;
  if (token.length <= 2) return 0.5;
  return 1 + Math.min(token.length, 10) / 10;
}

interface RankedLanguage {
  code: string;
  score: number;
  probability: number;
}

/** 对候选语言做词频 + 特征字符打分，并归一化为概率；按得分降序。 */
function profileCodeForCandidate(code: string): string {
  // 区划变体共用同一条语言画像；返回候选时再由 matchCandidate 还原成 es-mx。
  if (code === "es-mx") return "es";
  return code;
}

function rankLatinLanguages(text: string, candidates: readonly string[]): RankedLanguage[] {
  const raw = text.toLowerCase();
  const tokens = tokensOf(text);
  const scores = new Map<string, number>();
  const allowed = new Set(candidates.map(profileCodeForCandidate));
  for (const token of tokens) {
    const codes = LATIN_WORD_INDEX.get(token);
    if (!codes) continue;
    const weight = tokenWeight(token);
    for (const code of codes) {
      if (!allowed.has(code)) continue;
      scores.set(code, (scores.get(code) ?? 0) + weight / codes.length);
    }
  }
  for (const code of allowed) {
    let hintScore = 0;
    for (const [pattern, weight] of LATIN_CHAR_HINTS[code] ?? []) {
      const count = [...raw.matchAll(pattern)].length;
      if (count > 0) hintScore += Math.min(count, 6) * weight;
    }
    if (hintScore > 0) scores.set(code, (scores.get(code) ?? 0) + hintScore);
  }
  return normalizeScores(scores);
}

function rankCyrillicLanguages(text: string): RankedLanguage[] {
  const raw = text.toLowerCase();
  const tokens = tokensOf(text);
  const scores = new Map<string, number>();
  for (const token of tokens) {
    const codes = CYRILLIC_WORD_INDEX.get(token);
    if (!codes) continue;
    const weight = tokenWeight(token);
    for (const code of codes) {
      scores.set(code, (scores.get(code) ?? 0) + weight / codes.length);
    }
  }
  for (const [code, hints] of Object.entries(CYRILLIC_CHAR_HINTS)) {
    let hintScore = 0;
    for (const [pattern, weight] of hints) {
      const count = [...raw.matchAll(pattern)].length;
      if (count > 0) hintScore += Math.min(count, 8) * weight;
    }
    if (hintScore > 0) scores.set(code, (scores.get(code) ?? 0) + hintScore);
  }
  return normalizeScores(scores);
}

function normalizeScores(scores: Map<string, number>): RankedLanguage[] {
  const ranked = [...scores.entries()]
    .filter(([, score]) => score > 0)
    .map(([code, score]) => ({ code, score, probability: 0 }))
    .sort((a, b) => b.score - a.score || a.code.localeCompare(b.code));
  const total = ranked.reduce((sum, item) => sum + item.score, 0);
  return ranked.map((item) => ({ ...item, probability: total > 0 ? item.score / total : 0 }));
}

const CONFUSABLE_LATIN_GROUPS: readonly ReadonlySet<string>[] = [
  new Set(["id", "ms"]),
];

function sameConfusableGroup(a: string, b: string): boolean {
  return CONFUSABLE_LATIN_GROUPS.some((group) => group.has(a) && group.has(b));
}

function pickRanked(ranked: RankedLanguage[]): string | undefined {
  const best = ranked[0];
  if (!best) return undefined;
  const second = ranked[1];
  // 功能词/特征字符足够强，或领先第二名的概率优势明显时才下结论；
  // 证据太弱的短字幕交给英文兜底，避免把 “Hello world” 误判成其他语言。
  if (best.score < 0.8) return undefined;
  if (!second) return best.code;
  if (best.score >= second.score * 1.35 || best.probability - second.probability >= 0.12) {
    return best.code;
  }
  // 印尼语/马来语共享大量功能词，概率差距天然很小；有足够证据时取最高分，
  // 不再因为“分不开”退回英文，否则目标语言里的这两种语言永远识别不出来。
  if (best.score >= 2 && sameConfusableGroup(best.code, second.code)) {
    return best.code;
  }
  return undefined;
}

function pickCyrillic(ranked: RankedLanguage[]): string {
  const best = ranked[0];
  // 西里尔文内部主要靠特征字母区分；证据足够时取最高分，避免 kk/uk
  // 因与 ru 共享大量功能词而被概率门槛吃掉。
  if (best && best.score >= 2) return best.code;
  return "ru";
}

function detectHanLanguage(text: string): string {
  let strongCantonese = 0;
  let weakCantonese = 0;
  let traditional = 0;
  let simplified = 0;
  for (const char of text) {
    if (STRONG_CANTONESE_MARKERS.has(char)) strongCantonese += 1;
    if (WEAK_CANTONESE_MARKERS.has(char)) weakCantonese += 1;
    if (TRADITIONAL_MARKERS.has(char)) traditional += 1;
    if (SIMPLIFIED_MARKERS.has(char)) simplified += 1;
  }
  if (strongCantonese > 0 || weakCantonese >= 2) return "chinese-粤语";
  if (traditional > simplified && traditional >= 1) return "zh-tw";
  return "zh-CN";
}

function detectDominantScript(text: string): string | undefined {
  const counts: Record<ScriptKey, number> = {
    kana: countScript(text, "kana"),
    hangul: countScript(text, "hangul"),
    arabic: countScript(text, "arabic"),
    hebrew: countScript(text, "hebrew"),
    devanagari: countScript(text, "devanagari"),
    thai: countScript(text, "thai"),
    greek: countScript(text, "greek"),
    cyrillic: countScript(text, "cyrillic"),
    han: countScript(text, "han"),
    latin: countScript(text, "latin"),
  };
  const kanaAndHan = counts.kana + counts.han;
  if (counts.kana >= 1 && kanaAndHan > 0 && counts.kana / kanaAndHan >= 0.03) {
    return "ja";
  }

  // 只保留真正占主导的非拉丁脚本；夹在英文里的一个阿拉伯词/汉字不应
  // 把整段字幕判成另一种语言。
  const nonLatin: Array<[string, number]> = [
    ["ko", counts.hangul],
    ["ar", counts.arabic],
    ["he", counts.hebrew],
    ["hi", counts.devanagari],
    ["th", counts.thai],
    ["el", counts.greek],
    ["cyrillic", counts.cyrillic],
    ["han", counts.han],
  ];
  const dominant = nonLatin
    .filter(([, count]) => count > 0 && (counts.latin === 0 || count * 2 >= counts.latin))
    .sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0]))[0];
  if (dominant) {
    if (dominant[0] === "cyrillic") {
      return pickCyrillic(rankCyrillicLanguages(text));
    }
    if (dominant[0] === "han") {
      return detectHanLanguage(text);
    }
    return dominant[0];
  }
  // 拉丁字母为主：交给目标语言候选集做概率匹配。
  return undefined;
}

function detectLanguage(text: string, candidates: readonly string[]): string | undefined {
  const scripted = detectDominantScript(text);
  if (scripted) return scripted;
  const ranked = rankLatinLanguages(text, candidates);
  return pickRanked(ranked);
}

/** 去掉时间轴与标签，避免把 `-->` 等符号计入判断；不截断内容。 */
function stripSubtitleSyntax(text: string): string {
  return text
    .replace(/\d{2}:\d{2}:\d{2}[,.]\d{3}\s*-->\s*\d{2}:\d{2}:\d{2}[,.]\d{3}/g, " ")
    .replace(/<[^>]*>/g, " ");
}

/** 按 BOM / NUL 特征判定编码后解码；Windows 导出的 UTF-16 字幕不再被读成乱码。 */
function decodeSubtitleBytes(buffer: ArrayBuffer): string {
  const bytes = new Uint8Array(buffer);
  const hasUtf16leBom = bytes.length >= 2 && bytes[0] === 0xff && bytes[1] === 0xfe;
  const hasUtf16beBom = bytes.length >= 2 && bytes[0] === 0xfe && bytes[1] === 0xff;
  if (hasUtf16leBom) {
    return new TextDecoder("utf-16le").decode(buffer);
  }
  if (hasUtf16beBom) {
    const swapped = new Uint8Array(buffer.slice(2));
    for (let i = 0; i + 1 < swapped.length; i += 2) {
      const t = swapped[i];
      swapped[i] = swapped[i + 1];
      swapped[i + 1] = t;
    }
    return new TextDecoder("utf-16le").decode(swapped);
  }
  if (bytes.length >= 4 && bytes.length % 2 === 0) {
    let nul = 0;
    let nulOdd = 0;
    let nulEven = 0;
    for (let i = 0; i < bytes.length; i += 1) {
      if (bytes[i] !== 0) continue;
      nul += 1;
      if (i % 2 === 0) nulEven += 1;
      else nulOdd += 1;
    }
    if (nul > bytes.length / 8) {
      const littleEndian = nulOdd >= nulEven;
      const units = new Uint8Array(buffer.slice());
      if (!littleEndian) {
        for (let i = 0; i + 1 < units.length; i += 2) {
          const t = units[i];
          units[i] = units[i + 1];
          units[i + 1] = t;
        }
      }
      return new TextDecoder("utf-16le").decode(units);
    }
  }
  return new TextDecoder("utf-8").decode(buffer);
}

async function readSubtitleContent(file: File): Promise<string> {
  try {
    return stripSubtitleSyntax(decodeSubtitleBytes(await file.arrayBuffer()));
  } catch {
    return "";
  }
}

const CODE_ALIASES: Record<string, string> = {
  zh: "zh-CN",
  "zh-hans": "zh-CN",
  "zh-hans-cn": "zh-CN",
  "zh-sg": "zh-CN",
  "zh-cn": "zh-CN",
  "zh-hant": "zh-tw",
  "zh-hk": "zh-tw",
  "zh-mo": "zh-tw",
  "zh-tw": "zh-tw",
  pt: "pt-br",
  "pt-br": "pt-br",
  "pt-pt": "pt-br",
  es: "es",
  "es-mx": "es-mx",
  "chinese-粤语": "chinese-粤语",
};

function normalizeLanguageCode(code: string): string {
  const trimmed = code.trim();
  return CODE_ALIASES[trimmed.toLowerCase()] ?? trimmed;
}

/** 把识别结果适配到候选集的区划变体（如 es → es-mx、pt-br → pt）。 */
function matchCandidate(code: string, candidates: readonly string[]): string {
  if (!candidates.length) return code;
  const normalized = normalizeLanguageCode(code);
  const exact = candidates.find((item) => normalizeLanguageCode(item) === normalized);
  if (exact) return exact;
  const base = normalized.toLowerCase().split("-")[0];
  const regional = candidates.find(
    (item) => normalizeLanguageCode(item).toLowerCase().split("-")[0] === base,
  );
  return regional ?? normalized;
}

/** 从纯文本识别语种；供文件识别与测试共用，不读取文件名。 */
export function detectLanguageFromText(
  text: string,
  options: SubtitleLanguageOptions = {},
): string | undefined {
  const content = stripSubtitleSyntax(text).trim();
  if (!content) return undefined;
  const candidates =
    options.candidates && options.candidates.length > 0
      ? options.candidates.map(normalizeLanguageCode)
      : TARGET_LANGUAGE_CODES.map(normalizeLanguageCode);
  const detected = detectLanguage(content, candidates);
  return detected ? matchCandidate(detected, candidates) : undefined;
}

/** 仅按整份字幕内容做判断；无法区分拉丁语种时返回 undefined。 */
export async function detectSubtitleLanguage(
  file: File,
  options: SubtitleLanguageOptions = {},
): Promise<string | undefined> {
  const content = await readSubtitleContent(file);
  return content ? detectLanguageFromText(content, options) : undefined;
}

/**
 * 文件语言识别只使用内容：
 * 1. 字符脚本先分流（日/韩/阿/希/天城/泰/希腊/西里尔/汉字）；
 * 2. 拉丁字母按全部目标语言做概率匹配；
 * 3. 纯拉丁内容仍无法区分时按英文兜底。
 * 文件名不参与识别。
 */
export async function detectFileLanguage(
  file: File,
  options: SubtitleLanguageOptions = {},
): Promise<string | undefined> {
  const content = await readSubtitleContent(file);
  if (!content) return undefined;
  const detected = detectLanguageFromText(content, options);
  if (detected) return detected;
  // 有拉丁字符但证据不足：保持英文兜底，避免返回 undefined 让调用方填 und。
  return countScript(content, "latin") > 0 ? "en" : undefined;
}
