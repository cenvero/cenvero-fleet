// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Fleet.App.Controls;
using Microsoft.UI.Xaml.Media.Imaging;

namespace Fleet.App.Views;

/// <summary>A name is taken: which of the two shall be there, or both.</summary>
internal sealed partial class ClashDialog : ContentDialog
{
    private readonly CheckBox all = new() { FontSize = 13, MinHeight = 0, Margin = new(0, 14, 0, 0) };

    public ClashDialog(FileEntry file, FileEntry old, int count, string from, string to)
    {
        Style = Paint.Style("DefaultContentDialogStyle");
        Title = "Replace or skip files";
        CloseButtonText = "Cancel";
        DefaultButton = ContentDialogButton.None;
        var what = file.IsFolder ? "folder" : "file";
        var list = new StackPanel { Width = 440, Spacing = 4, Children = { new TextBlock { Text = $"{(to.Length > 0 ? to : "This PC")} already has a {what} named “{file.Name}” there.", TextWrapping = TextWrapping.Wrap, Margin = new(0, 0, 0, 10) } } };
        if (!file.IsFolder && !old.IsFolder)
        {
            // Which one is newer or larger is what one decides by.
            string Facts(FileEntry entry) => string.Join(", ", new[] { Numbers.Kilobytes(entry.Size), entry.At is { } at ? at.ToLocalTime().ToString("g", System.Globalization.CultureInfo.CurrentCulture) : "" }.Where(t => t.Length > 0));
            string Than(FileEntry a, FileEntry b) => a.At is { } x && b.At is { } y && Math.Abs((x - y).TotalSeconds) > 2 ? x > y ? ", newer" : ", older" : "";
            var facts = new Grid { ColumnSpacing = 12, RowSpacing = 4, Margin = new(0, 0, 0, 12), ColumnDefinitions = { new() { Width = GridLength.Auto }, new() }, RowDefinitions = { new(), new() } };
            foreach (var (row, (name, words)) in new[] { ($"New, from {(from.Length > 0 ? from : "this PC")}", Facts(file) + Than(file, old)), ("There already", Facts(old) + Than(old, file)) }.Index())
                foreach (var (column, text) in new[] { name, words }.Index())
                {
                    var word = new TextBlock { Text = text, Style = Paint.Style(column == 0 ? "FileFact" : "FileText"), Margin = default };
                    Grid.SetRow(word, row);
                    Grid.SetColumn(word, column);
                    facts.Children.Add(word);
                }
            list.Children.Add(facts);
        }
        void Add(string glyph, string title, string about, Clash answer)
        {
            var words = new StackPanel { Children = { new TextBlock { Text = title }, new TextBlock { Text = about, Style = Paint.Style("FileFact"), Margin = default, TextWrapping = TextWrapping.Wrap } } };
            Grid.SetColumn(words, 1);
            var button = new Button { HorizontalAlignment = HorizontalAlignment.Stretch, HorizontalContentAlignment = HorizontalAlignment.Left, Padding = new(12, 8, 12, 9), Content = new Grid { ColumnSpacing = 12, ColumnDefinitions = { new() { Width = GridLength.Auto }, new() }, Children = { new FontIcon { Glyph = glyph, FontSize = 16 }, words } } };
            AutomationProperties.SetName(button, title);
            button.Click += (_, _) => { Answer = answer; Hide(); };
            list.Children.Add(button);
        }
        if (file.IsFolder) Add("\uE8DE", "Put both together", "What is only in one of them stays, and files with the same name are replaced", Clash.Replace);
        else Add("\uE8AB", "Replace the file", "The one that is there now is gone then", Clash.Replace);
        Add("\uE72B", $"Skip this {what}", "Nothing is copied", Clash.Skip);
        Add("\uE8C8", "Keep both", $"The new one gets another name, such as “{FileNames.Free(file.Name, file.IsFolder, new HashSet<string> { file.Name })}”", Clash.Both);
        if (count > 1) { all.Content = $"Do this for all {count} with a name that is taken"; list.Children.Add(all); }
        Content = list;
    }

    /// <summary>Null when nothing shall be copied at all.</summary>
    public Clash? Answer { get; private set; }
    public bool ForAll => all.IsChecked == true;
}

/// <summary>All there is to know about files, and who may do what with them.</summary>
internal sealed partial class PropertiesDialog : ContentDialog
{
    private readonly CancellationTokenSource closed = new();
    private readonly MainWindow main = MainWindow.Current;

    public PropertiesDialog(string server, PathStyle style, IReadOnlyList<FileEntry> files, Action changed)
    {
        Style = Paint.Style("DefaultContentDialogStyle");
        var one = files.Count == 1 ? files[0] : null;
        (Title, CloseButtonText, DefaultButton) = (one is null ? $"{files.Count} items" : $"{one.Name} – Properties", "Close", ContentDialogButton.Close);
        var sharp = main.Content.XamlRoot.RasterizationScale;
        var pairs = new Grid { ColumnSpacing = 18, RowSpacing = 7, ColumnDefinitions = { new() { Width = new(104) }, new() } };
        TextBlock Add(string name, string text)
        {
            var word = new TextBlock { Text = text, Style = Paint.Style("FileText"), TextTrimming = TextTrimming.None, TextWrapping = TextWrapping.Wrap, IsTextSelectionEnabled = true };
            var label = new TextBlock { Text = name, Style = Paint.Style("FileFact"), Margin = default, VerticalAlignment = VerticalAlignment.Top };
            pairs.RowDefinitions.Add(new() { Height = GridLength.Auto });
            Grid.SetRow(word, pairs.RowDefinitions.Count - 1);
            Grid.SetRow(label, pairs.RowDefinitions.Count - 1);
            Grid.SetColumn(word, 1);
            pairs.Children.Add(label);
            pairs.Children.Add(word);
            return word;
        }
        var kinds = files.Select(ShellIcons.Type).Distinct().ToList();
        Add("Type", kinds.Count == 1 ? kinds[0] : "Several types");
        Add("Where", $"{(server.Length > 0 ? server : "This PC")}, {style.Parent(files[0].Path)}");
        var size = Add("Size", files.Any(f => f.IsFolder) ? "Counting" : Size(files.Sum(f => f.Size)));
        var inside = files.Any(f => f.IsFolder) ? Add("Contains", "Counting") : null;
        if (one?.At is { Year: > 1601 } at) Add("Modified", at.ToLocalTime().ToString("F", System.Globalization.CultureInfo.CurrentCulture));
        var all = new StackPanel { Width = 420, Spacing = 16, Children = { pairs } };
        if (one is not null) all.Children.Insert(0, new Image { Source = ShellIcons.For(one.Name, one.IsFolder, one.IsLink, 48, sharp), Width = 48, Height = 48, HorizontalAlignment = HorizontalAlignment.Left });
        // Windows has another way of saying who may do what. The top of a place has nobody to ask.
        if (one is { IsLink: false, Mode: > 0 } && !style.Windows) all.Children.Add(Rights(server, one, changed));
        Content = new ScrollViewer { Style = Paint.Style("PageScroller"), Content = all };
        Closed += (_, _) => closed.Cancel();
        if (inside is not null) Count(server, files, size, inside);
    }

    private static string Size(long size) => $"{Numbers.Bytes(size)}{(size >= 1024 ? $" ({size.ToString("N0", System.Globalization.CultureInfo.CurrentCulture)} bytes)" : "")}";

    /// <summary>What is in the folders, one after the other, until all are counted or it is closed.</summary>
    private async void Count(string server, IReadOnlyList<FileEntry> files, TextBlock size, TextBlock inside)
    {
        const int most = 3000;
        long bytes = files.Where(f => !f.IsFolder).Sum(f => f.Size);
        int count = files.Count(f => !f.IsFolder), folders = 0, denied = 0, read = 0;
        Queue<string> rest = new(files.Where(f => f.IsFolder && !f.IsLink).Select(f => f.Path));
        void Say(bool isAll)
        {
            var more = isAll ? "" : "more than ";
            (size.Text, inside.Text) = (Fields.Capital(more + Size(bytes)), Fields.Capital($"{more}{(count == 1 ? "1 file" : $"{count:N0} files")}, {(folders == 1 ? "1 folder" : $"{folders:N0} folders")}{(denied > 0 ? $", {denied} could not be read" : "")}"));
        }
        while (rest.TryDequeue(out var folder) && main.Model.Files is { } all)
        {
            if (++read > most) { Say(false); return; }
            try
            {
                foreach (var entry in (await all.Folder(server, folder, hidden: true, closed.Token)).Entries)
                    if (entry.IsDir) { folders++; rest.Enqueue(entry.Path); } else { count++; bytes += entry.Size; }
            }
            catch (OperationCanceledException) { return; }
            catch (FleetError) { denied++; }
            if (read % 10 == 0) Say(false);
        }
        Say(true);
    }

    /// <summary>A tick for each who and what. It is saved with a button, as a wrong one can lock somebody out.</summary>
    private StackPanel Rights(string server, FileEntry file, Action changed)
    {
        FileRights before = new(file.Mode), rights = before;
        var words = new TextBlock { Style = Paint.Style("FileFact"), Margin = default, FontFamily = (Microsoft.UI.Xaml.Media.FontFamily)Application.Current.Resources["Mono"] };
        var wrong = new TextBlock { Style = Paint.Style("FieldError"), Visibility = Visibility.Collapsed };
        var save = new Button { Content = "Save", IsEnabled = false };
        AutomationProperties.SetName(save, "Save who may do what");
        void Say() => (words.Text, save.IsEnabled) = ($"{rights}  {rights.Octal}", rights != before);
        var ticks = new Grid { ColumnSpacing = 8, ColumnDefinitions = { new() { Width = new(104) }, new(), new(), new() } };
        foreach (var (who, name) in new[] { "Owner", "Group", "Everybody" }.Index())
        {
            ticks.RowDefinitions.Add(new());
            var label = new TextBlock { Text = name, Style = Paint.Style("FileFact"), Margin = default };
            Grid.SetRow(label, who);
            ticks.Children.Add(label);
            foreach (var (what, can) in new[] { "Read", "Change", file.IsFolder ? "Open" : "Run" }.Index())
            {
                var tick = new CheckBox { Content = new TextBlock { Text = can, FontSize = 12 }, IsChecked = rights[who, what], MinWidth = 0, MinHeight = 28 };
                AutomationProperties.SetName(tick, $"{name}: {can.ToLowerInvariant()}");
                tick.Click += (_, _) => { rights = rights.With(who, what, tick.IsChecked == true); Say(); };
                Grid.SetRow(tick, who);
                Grid.SetColumn(tick, what + 1);
                ticks.Children.Add(tick);
            }
        }
        save.Click += async (_, _) =>
        {
            if (main.Model.Files is not { } files) return;
            save.IsEnabled = false;
            wrong.Visibility = Visibility.Collapsed;
            try { await files.SetMode(server, file.Path, rights.Octal); before = rights; changed(); }
            catch (FleetError problem) { (wrong.Text, wrong.Visibility) = (problem.Message, Visibility.Visible); }
            Say();
        };
        Say();
        return new StackPanel { Spacing = 8, Children = { new TextBlock { Text = "Who may do what", Style = Paint.Style("FileText"), FontWeight = Microsoft.UI.Text.FontWeights.SemiBold }, ticks, new StackPanel { Orientation = Orientation.Horizontal, Spacing = 14, Children = { save, words } }, wrong } };
    }
}

/// <summary>What is in a file, beside the list: a picture, the beginning of a text, or what is known about it.</summary>
internal sealed partial class FilePreview : UserControl
{
    private readonly MainWindow main = MainWindow.Current;
    private readonly TextBlock name = new() { TextWrapping = TextWrapping.Wrap, FontSize = 14, FontWeight = Microsoft.UI.Text.FontWeights.SemiBold, IsTextSelectionEnabled = true };
    private readonly TextBlock facts = new() { Style = Paint.Style("FileFact"), Margin = default, TextWrapping = TextWrapping.Wrap };
    private readonly Image picture = new() { MaxHeight = 320, Stretch = Microsoft.UI.Xaml.Media.Stretch.Uniform, StretchDirection = StretchDirection.DownOnly, HorizontalAlignment = HorizontalAlignment.Left };
    private readonly Image sign = new() { Width = 72, Height = 72, HorizontalAlignment = HorizontalAlignment.Left };
    private readonly TextBlock words = new() { Style = Paint.Style("Code"), FontSize = 11.5, LineHeight = 17, TextWrapping = TextWrapping.Wrap, IsTextSelectionEnabled = true };
    private readonly TextBlock nothing = new() { Style = Paint.Style("FileFact"), Margin = default, TextWrapping = TextWrapping.Wrap };
    private string shown = "-";
    private int asked;

    public FilePreview()
    {
        AutomationProperties.SetName(this, "Preview");
        Content = new ScrollViewer { Style = Paint.Style("PageScroller"), Padding = new(16, 16, 16, 16), Content = new StackPanel { Spacing = 12, Children = { sign, picture, new StackPanel { Spacing = 4, Children = { name, facts } }, words, nothing } } };
    }

    /// <summary>What it says now, for the test.</summary>
    internal string Words => words.Text;

    public async void Show(string server, FileEntry? file, int count, double sharp)
    {
        var next = file is null ? $"{count}" : $"{server} {file.Path} {file.At} {file.Size}";
        if (next == shown) return;
        shown = next;
        var mine = ++asked;
        (picture.Source, picture.Visibility, words.Text, nothing.Text) = (null, Visibility.Collapsed, "", "");
        (name.Text, facts.Text) = (file?.Name ?? "", "");
        (sign.Source, sign.Visibility) = (file is null ? null : ShellIcons.For(file.Name, file.IsFolder, file.IsLink, 72, sharp), file is null ? Visibility.Collapsed : Visibility.Visible);
        if (file is null) { nothing.Text = count == 0 ? "Choose a file to see what is in it." : $"{count} items are chosen."; return; }
        facts.Text = string.Join(Environment.NewLine, new[] { ShellIcons.Type(file), file.IsFolder ? "" : Numbers.Bytes(file.Size), file.At is { Year: > 1601 } at ? at.ToLocalTime().ToString("g", System.Globalization.CultureInfo.CurrentCulture) : "" }.Where(t => t.Length > 0));
        if (file.IsFolder || file.IsLink || main.Model.Files is not { } files) return;
        // Arrows run through a folder faster than a server answers.
        await Task.Delay(180);
        if (mine != asked) return;
        try
        {
            if (file.IsPicture)
            {
                var bytes = await files.Picture(server, file.Path);
                if (mine != asked) return;
                if (bytes.Length == 0) { nothing.Text = "There is no preview of this file."; return; }
                var bitmap = new BitmapImage { DecodePixelType = DecodePixelType.Logical, DecodePixelWidth = 320 };
                bitmap.ImageFailed += (_, _) => { if (mine == asked) nothing.Text = "This picture can’t be shown."; };
                using var stream = new MemoryStream(bytes);
                await bitmap.SetSourceAsync(stream.AsRandomAccessStream());
                if (mine != asked) return;
                (picture.Source, picture.Visibility, sign.Visibility) = (bitmap, Visibility.Visible, Visibility.Collapsed);
                AutomationProperties.SetName(picture, $"Preview of {file.Name}");
                return;
            }
            if (file.IsArchive) { nothing.Text = "There is no preview of an archive. “Unpack here” in the menu of the file shows what is in it."; return; }
            var text = await files.Preview(server, file.Path);
            if (mine != asked) return;
            const int most = 8000;
            if (text.Binary) nothing.Text = "There is no preview of this file.";
            else if (text.Content.Length == 0) nothing.Text = "This file is empty.";
            else { words.Text = text.Content.Length > most ? text.Content[..most] : text.Content; nothing.Text = text.Truncated || text.Content.Length > most ? "This is only its beginning." : ""; }
        }
        catch (OperationCanceledException) { /* it was left */ }
        catch (FleetError problem) { if (mine == asked) nothing.Text = problem.Message; }
        catch (Exception problem) when (problem is System.Runtime.InteropServices.COMException or ArgumentException) { if (mine == asked) nothing.Text = "This picture can’t be shown."; }
    }
}
