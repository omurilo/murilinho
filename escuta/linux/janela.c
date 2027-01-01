// Janela do Murilinho Escuta no Linux. Mostra, em um app próprio, a página que
// o comando escuta open serve neste computador.
//
// Entrada padrão: a primeira linha é o endereço, que só abre uma vez. Cada
// linha "mostrar" seguinte traz a janela para a frente. O fim da entrada fecha.
// O programa termina quando a janela fecha, e quem o abriu salva o que estiver
// gravando.
#include <gio/gunixinputstream.h>
#include <gtk/gtk.h>
#include <string.h>
#include <unistd.h>
#include <webkit2/webkit2.h>

static GtkWindow *window;
static WebKitWebView *view;
static char *home; // http://127.0.0.1:PORTA/

// O título da página começa com um sinal enquanto há gravação.
static gboolean recording(void) {
  const char *title = webkit_web_view_get_title(view);
  return title && (g_str_has_prefix(title, "●") || g_str_has_prefix(title, "Ⅱ"));
}

static gboolean closing(GtkWidget *w, GdkEvent *e, gpointer d) {
  (void)w, (void)e, (void)d;
  if (!recording()) return FALSE;
  GtkWidget *ask = gtk_message_dialog_new(window, GTK_DIALOG_MODAL, GTK_MESSAGE_QUESTION, GTK_BUTTONS_NONE, "Encerrar a gravação?");
  gtk_message_dialog_format_secondary_text(GTK_MESSAGE_DIALOG(ask), "O que já foi ouvido fica salvo.");
  gtk_dialog_add_button(GTK_DIALOG(ask), "Continuar gravando", GTK_RESPONSE_CANCEL);
  gtk_dialog_add_button(GTK_DIALOG(ask), "Encerrar e sair", GTK_RESPONSE_ACCEPT);
  gtk_dialog_set_default_response(GTK_DIALOG(ask), GTK_RESPONSE_CANCEL);
  int answer = gtk_dialog_run(GTK_DIALOG(ask));
  gtk_widget_destroy(ask);
  return answer != GTK_RESPONSE_ACCEPT;
}

static void titled(GObject *o, GParamSpec *p, gpointer d) {
  (void)o, (void)p, (void)d;
  const char *title = webkit_web_view_get_title(view);
  if (title && *title) gtk_window_set_title(window, title);
}

// Só a página do Escuta abre aqui.
static gboolean allowed(const char *uri) {
  return uri && (g_str_has_prefix(uri, home) || (g_str_has_prefix(uri, "blob:") && g_str_has_prefix(uri + 5, home)));
}

static gboolean decide(WebKitWebView *v, WebKitPolicyDecision *d, WebKitPolicyDecisionType type, gpointer u) {
  (void)v, (void)u;
  if (type == WEBKIT_POLICY_DECISION_TYPE_RESPONSE) return FALSE;
  WebKitNavigationAction *a = webkit_navigation_policy_decision_get_navigation_action(WEBKIT_NAVIGATION_POLICY_DECISION(d));
  if (type == WEBKIT_POLICY_DECISION_TYPE_NEW_WINDOW_ACTION || !allowed(webkit_uri_request_get_uri(webkit_navigation_action_get_request(a)))) {
    webkit_policy_decision_ignore(d);
    return TRUE;
  }
  return FALSE;
}

static gboolean place(WebKitDownload *download, char *name, gpointer u) {
  (void)u;
  GtkFileChooserNative *ask = gtk_file_chooser_native_new("Salvar", window, GTK_FILE_CHOOSER_ACTION_SAVE, "Salvar", "Cancelar");
  GtkFileChooser *c = GTK_FILE_CHOOSER(ask);
  const char *folder = g_get_user_special_dir(G_USER_DIRECTORY_DOWNLOAD);
  gtk_file_chooser_set_current_folder(c, folder ? folder : g_get_home_dir());
  gtk_file_chooser_set_do_overwrite_confirmation(c, TRUE);
  gtk_file_chooser_set_current_name(c, name && *name ? name : "escuta");
  if (gtk_native_dialog_run(GTK_NATIVE_DIALOG(ask)) == GTK_RESPONSE_ACCEPT) {
    char *uri = gtk_file_chooser_get_uri(c);
    webkit_download_set_allow_overwrite(download, TRUE);
    webkit_download_set_destination(download, uri);
    g_free(uri);
  } else {
    webkit_download_cancel(download);
  }
  g_object_unref(ask);
  return TRUE;
}

static void saving(WebKitWebContext *c, WebKitDownload *download, gpointer u) {
  (void)c, (void)u;
  g_signal_connect(download, "decide-destination", G_CALLBACK(place), NULL);
}

static void heard(GObject *in, GAsyncResult *r, gpointer u) {
  (void)u;
  char *line = g_data_input_stream_read_line_finish(G_DATA_INPUT_STREAM(in), r, NULL, NULL);
  if (!line) {
    gtk_main_quit();
    return;
  }
  if (!strcmp(line, "mostrar")) gtk_window_present(window);
  g_free(line);
  g_data_input_stream_read_line_async(G_DATA_INPUT_STREAM(in), G_PRIORITY_DEFAULT, NULL, heard, NULL);
}

int main(int argc, char **argv) {
  g_set_prgname("murilinho-escuta"); // liga a janela ao ícone do menu
  if (!gtk_init_check(&argc, &argv)) return 3; // sem tela
  GDataInputStream *in = g_data_input_stream_new(g_unix_input_stream_new(STDIN_FILENO, FALSE));
  char *address = g_data_input_stream_read_line(in, NULL, NULL, NULL);
  const char *query = address ? strstr(address, "/?") : NULL;
  if (!query || !g_str_has_prefix(address, "http://127.0.0.1:")) return 2;
  home = g_strndup(address, query - address + 1);

  // Nada da página fica no disco.
  WebKitWebContext *context = webkit_web_context_new_ephemeral();
  g_signal_connect(context, "download-started", G_CALLBACK(saving), NULL);
  view = WEBKIT_WEB_VIEW(webkit_web_view_new_with_context(context));
  WebKitSettings *s = webkit_web_view_get_settings(view);
  webkit_settings_set_media_playback_requires_user_gesture(s, FALSE);
  g_signal_connect(view, "decide-policy", G_CALLBACK(decide), NULL);
  g_signal_connect(view, "notify::title", G_CALLBACK(titled), NULL);

  window = GTK_WINDOW(gtk_window_new(GTK_WINDOW_TOPLEVEL));
  gtk_window_set_title(window, "Murilinho Escuta");
  gtk_window_set_icon_name(window, "murilinho-escuta");
  gtk_window_set_default_size(window, 1060, 760);
  g_signal_connect(window, "delete-event", G_CALLBACK(closing), NULL);
  g_signal_connect(window, "destroy", G_CALLBACK(gtk_main_quit), NULL);
  gtk_container_add(GTK_CONTAINER(window), GTK_WIDGET(view));
  gtk_widget_show_all(GTK_WIDGET(window));
  webkit_web_view_load_uri(view, address);
  g_data_input_stream_read_line_async(in, G_PRIORITY_DEFAULT, NULL, heard, NULL);
  gtk_main();
  return 0;
}
